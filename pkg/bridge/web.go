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

package bridge

import (
	"embed"
	"net/http"
	"strconv"
)

// webFS holds the cloudtty terminal frontend. It is the same inline build
// that ttyd serves, embedded so a bridge Pod only needs its own binary.
// Regenerate it from html/src with (node 18.16.0):
//
//	cd html && yarn install --frozen-lockfile && yarn inline
//	cp html/dist/inline.html pkg/bridge/web/index.html
//
// .github/workflows/check-bridge-frontend.yaml verifies this file stays in
// sync with the frontend sources.
//
//go:embed web/index.html
var webFS embed.FS

const indexHTMLPath = "web/index.html"

// FrontendHandler serves the terminal page at any non-reserved path. The
// frontend derives its WebSocket URL from window.location.pathname, so
// serving it at "/" is enough for direct NodePort access; an Ingress route
// prefix works too as long as it rewrites /ws to the bridge.
func FrontendHandler() http.Handler {
	body, err := webFS.ReadFile(indexHTMLPath)
	if err != nil {
		// embed guarantees the file exists at build time; keep a clear panic
		// instead of serving a silently broken page.
		panic("bridge: embedded frontend missing: " + err.Error())
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	})
}

// TokenHandler implements the /token endpoint the frontend calls on open.
// The bridge has no separate auth token: authentication happens through the
// sandbox identity, so the token is intentionally empty.
func TokenHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"token":""}`))
	})
}
