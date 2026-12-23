/*
Copyright 2022-2026 The CloudTTY Authors.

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

package utils

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func CreateOrUpdateService(c client.Client, service *corev1.Service) error {
	var newer corev1.Service
	if err := c.Get(context.TODO(), client.ObjectKeyFromObject(service), &newer); err != nil {
		if apierrors.IsNotFound(err) {
			return c.Create(context.TODO(), service)
		}

		return err
	}

	service.ResourceVersion = newer.ResourceVersion
	return c.Update(context.TODO(), service)
}
