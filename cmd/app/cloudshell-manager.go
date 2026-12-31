/*
Copyright The CloudTTY Authors.

SPDX-License-Identifier: Apache-2.0

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package app

import (
	"context"
	"fmt"
	"net/http"
	nhpprof "net/http/pprof"
	"os"

	"github.com/cloudtty/cloudtty/pkg/constants"
	"github.com/cloudtty/cloudtty/pkg/controllers"
	"github.com/cloudtty/cloudtty/pkg/generated/informers/externalversions"

	"github.com/spf13/cobra"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/leaderelection"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
	cliflag "k8s.io/component-base/cli/flag"
	"k8s.io/component-base/cli/globalflag"
	"k8s.io/component-base/logs"
	logsv1 "k8s.io/component-base/logs/api/v1"
	"k8s.io/component-base/term"
	"k8s.io/component-base/version/verflag"
	"k8s.io/klog/v2"

	gatewayinformers "sigs.k8s.io/gateway-api/pkg/client/informers/externalversions"

	"github.com/cloudtty/cloudtty/cmd/app/config"
	"github.com/cloudtty/cloudtty/cmd/app/options"
	"github.com/cloudtty/cloudtty/pkg/utils/feature"
	"github.com/cloudtty/cloudtty/pkg/version"
	worerkpool "github.com/cloudtty/cloudtty/pkg/workerpool"
)

func init() {
	runtime.Must(logsv1.AddFeatureGates(feature.MutableFeatureGate))
}

// NewCloudShellManagerCommand creates a *cobra.Command object with default parameters
func NewCloudShellManagerCommand(ctx context.Context) *cobra.Command {
	opts, _ := options.NewOptions()

	cmd := &cobra.Command{
		Use:   "cloudshell-manager",
		Short: `Run this command in order to run cloudshell controller manager`,
		RunE: func(cmd *cobra.Command, args []string) error {
			verflag.PrintAndExitIfRequested()

			// Activate logging as soon as possible, after that
			// show flags with the final logging configuration.
			if err := logsv1.ValidateAndApply(opts.Logs, feature.FeatureGate); err != nil {
				fmt.Fprintf(os.Stderr, "%v\n", err)
				os.Exit(1)
			}
			cliflag.PrintFlags(cmd.Flags())

			config, err := opts.Config()
			if err != nil {
				return err
			}

			return Run(ctx, config)
		},
		Args: func(cmd *cobra.Command, args []string) error {
			for _, arg := range args {
				if len(arg) > 0 {
					return fmt.Errorf("%q does not take any arguments, got %q", cmd.CommandPath(), args)
				}
			}
			return nil
		},
	}

	namedFlagSets := opts.Flags()
	verflag.AddFlags(namedFlagSets.FlagSet("global"))
	globalflag.AddGlobalFlags(namedFlagSets.FlagSet("global"), cmd.Name(), logs.SkipLoggingConfigurationFlags())

	fs := cmd.Flags()
	for _, f := range namedFlagSets.FlagSets {
		fs.AddFlagSet(f)
	}

	cols, _, _ := term.TerminalSize(cmd.OutOrStdout())
	cliflag.SetUsageAndHelpFunc(cmd, namedFlagSets, cols)

	return cmd
}

func Run(ctx context.Context, config *config.Config) error {
	// To help debugging, immediately log version
	klog.Infof("cloudshell-controller-manager version: %s", version.Get())
	klog.InfoS("Golang settings", "GOGC", os.Getenv("GOGC"), "GOMAXPROCS", os.Getenv("GOMAXPROCS"), "GOTRACEBACK", os.Getenv("GOTRACEBACK"))

	// Start the pprof server before leader election so it stays reachable even
	// when this instance is not (or fails to become) the leader, which is exactly
	// the situation we want to be able to profile.
	if config.EnablePprof {
		go serveProfiling(ctx, config.ProfilingBindAddress)
	}

	if !config.LeaderElection.LeaderElect {
		return StartControllers(config, ctx.Done())
	}

	id, err := os.Hostname()
	if err != nil {
		return err
	}

	// add an uniquifier so that two processes on the same host don't accidentally both become active
	id += "_" + string(uuid.NewUUID())

	rl, err := resourcelock.NewFromKubeconfig(
		config.LeaderElection.ResourceLock,
		config.LeaderElection.ResourceNamespace,
		config.LeaderElection.ResourceName,
		resourcelock.ResourceLockConfig{
			Identity:      id,
			EventRecorder: config.EventRecorder,
		},
		config.Kubeconfig,
		config.LeaderElection.RenewDeadline.Duration,
	)
	if err != nil {
		return fmt.Errorf("failed to create resource lock: %w", err)
	}

	leaderelection.RunOrDie(context.TODO(), leaderelection.LeaderElectionConfig{
		Name:          config.LeaderElection.ResourceName,
		Lock:          rl,
		LeaseDuration: config.LeaderElection.LeaseDuration.Duration,
		RenewDeadline: config.LeaderElection.RenewDeadline.Duration,
		RetryPeriod:   config.LeaderElection.RetryPeriod.Duration,

		Callbacks: leaderelection.LeaderCallbacks{
			OnStartedLeading: func(_ context.Context) {
				_ = StartControllers(config, ctx.Done())
			},
			OnStoppedLeading: func() {
				klog.InfoS("leaderelection lost")
			},
		},
	})

	return nil
}

func StartControllers(c *config.Config, stopCh <-chan struct{}) error {
	ownerExist, err := labels.NewRequirement(constants.WorkerOwnerLabelKey, selection.Exists, nil)
	if err != nil {
		return err
	}

	labelsSelector := labels.NewSelector().Add(*ownerExist)

	factory := informers.NewSharedInformerFactoryWithOptions(c.KubeClient, 0,
		informers.WithTweakListOptions(func(opts *metav1.ListOptions) {
			opts.LabelSelector = labelsSelector.String()
		}))

	podInformer := factory.Core().V1().Pods()
	pool := worerkpool.New(c.Client, c.CoreWorkerLimit, c.MaxWorkerLimit, podInformer)

	informerFactory := externalversions.NewSharedInformerFactory(c.CloudShellClient, 0)
	informer := informerFactory.Cloudshell().V1alpha1().CloudShells()
	var gatewayInformerFactory gatewayinformers.SharedInformerFactory
	var gatewayRouteInformer cache.SharedIndexInformer
	if c.GatewayAPIGatewayName != "" && c.GatewayAPIGatewayNamespace != "" {
		gatewayInformerFactory = gatewayinformers.NewSharedInformerFactory(c.GatewayAPIClient, 0)
		gatewayRouteInformer = gatewayInformerFactory.Gateway().V1beta1().HTTPRoutes().Informer()
	}
	controller := controllers.New(c.Client, c.KubeClient, c.CloudShellClient, c.Kubeconfig, pool, c.CloudShellImage, c.NodeSelector, c.Resources, informer, podInformer,
		gatewayRouteInformer, c.GatewayAPIGatewayName, c.GatewayAPIGatewayNamespace, c.GatewayAPISectionName)
	// Configure the generic backend path. Empty BridgeImage falls back to the
	// package default; nil backendTypes uses the built-in registry (echo,
	// cubesandbox). Legacy deployments that never set --bridge-image are unaffected.
	controller.WithBridgeConfig(c.BridgeImage, nil)

	factory.Start(stopCh)
	informerFactory.Start(stopCh)
	if gatewayInformerFactory != nil {
		gatewayInformerFactory.Start(stopCh)
	}

	go pool.Run(stopCh)
	go controller.Run(1, stopCh)

	<-stopCh
	return nil
}

// serveProfiling runs an HTTP server exposing the net/http/pprof debugging
// endpoints. It registers the handlers on a dedicated mux (rather than the
// global DefaultServeMux) so pprof is only ever reachable through this server.
// The server is shut down when ctx is cancelled.
func serveProfiling(ctx context.Context, addr string) {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", nhpprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", nhpprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", nhpprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", nhpprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", nhpprof.Trace)

	srv := &http.Server{Addr: addr, Handler: mux}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()

	klog.Infof("Starting pprof server on %s", addr)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		klog.Errorf("pprof server error: %v", err)
	}
}
