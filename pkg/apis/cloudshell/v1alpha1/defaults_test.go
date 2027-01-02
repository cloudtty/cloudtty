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
	"testing"

	"k8s.io/apimachinery/pkg/runtime"

	"github.com/cloudtty/cloudtty/pkg/constants"
)

func TestAddToSchemeRegistersDefaults(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme() error = %v", err)
	}

	cloudShell := &CloudShell{}
	scheme.Default(cloudShell)

	if cloudShell.Spec.CommandAction != "bash" {
		t.Errorf("CommandAction = %q, want %q", cloudShell.Spec.CommandAction, "bash")
	}
	if cloudShell.Spec.ExposeMode != ExposureServiceNodePort {
		t.Errorf("ExposeMode = %q, want %q", cloudShell.Spec.ExposeMode, ExposureServiceNodePort)
	}
	if cloudShell.Spec.Image != constants.DefaultTtydImage {
		t.Errorf("Image = %q, want %q", cloudShell.Spec.Image, constants.DefaultTtydImage)
	}
}
