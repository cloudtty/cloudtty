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

package v1alpha1

import (
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/cloudtty/cloudtty/pkg/constants"
)

func init() {
	localSchemeBuilder.Register(addDefaultingFuncs)
}

func addDefaultingFuncs(scheme *runtime.Scheme) error {
	return RegisterDefaults(scheme)
}

// RegisterDefaults adds defaulters functions to the given scheme.
// Public to allow building arbitrary schemes.
// All generated defaulters are covering - they call all nested defaulters.
func RegisterDefaults(scheme *runtime.Scheme) error {
	scheme.AddTypeDefaultingFunc(&CloudShell{}, func(obj interface{}) { SetObjectDefaultsCloudShell(obj.(*CloudShell)) })
	return nil
}

// SetObjectDefaultsCloudShell set defaults for cloudshell
func SetObjectDefaultsCloudShell(in *CloudShell) {
	setDefaultsCloudShell(in)
}

func setDefaultsCloudShell(obj *CloudShell) {
	if len(obj.Spec.CommandAction) == 0 {
		obj.Spec.CommandAction = "bash"
	}

	if len(obj.Spec.ExposeMode) == 0 {
		obj.Spec.ExposeMode = ExposureServiceNodePort
	}

	if len(obj.Spec.Image) == 0 {
		obj.Spec.Image = constants.DefaultTtydImage
	}
}
