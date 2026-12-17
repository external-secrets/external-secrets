/*
Copyright © The ESO Authors

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    https://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
)

// cacheSyncTimeout is the per-call WaitForCacheSync deadline.
const cacheSyncTimeout = 2 * time.Second

// TestCacheSyncReadiness verifies the cache readiness probe behavior.
func TestCacheSyncReadiness(t *testing.T) {
	logf.SetLogger(zap.New(zap.WriteTo(os.Stderr)))
	cfg := startEnvtest(t)

	admin, err := client.New(cfg, client.Options{Scheme: scheme})
	require.NoError(t, err)

	// Negative case: the service account has no RBAC rules, so the
	// ExternalSecret informer cannot list/watch objects (see issue #6679).
	t.Run("not ready without RBAC", func(t *testing.T) {
		ns := createNamespace(t, admin)
		observer := startManager(t, cfg, "eso-restricted")

		require.Equal(t, http.StatusOK, getStatus(t, observer.healthBase+"/healthz"),
			"liveness probe should return 200 regardless of cache state")

		createExternalSecret(t, admin, ns)

		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(time.Second) {
			require.Equal(t, http.StatusInternalServerError, getStatus(t, observer.healthBase+"/readyz"),
				"readiness probe should return 500 while cache is not synced (RBAC missing)")
		}
		require.Zero(t, observer.reconciled.Load(),
			"ExternalSecret should remain unreconciled while cache is not synced")
	})

	// Positive case: the service account gets the necessary RBAC permissions,
	// so the manager cache is eventually synchronized.
	t.Run("ready with RBAC", func(t *testing.T) {
		const sa = "eso-with-rbac"
		grantRBAC(t, admin, sa)
		ns := createNamespace(t, admin)
		observer := startManager(t, cfg, sa)

		require.Eventually(t, func() bool {
			return getStatusNoFail(observer.healthBase+"/readyz") == http.StatusOK
		}, 30*time.Second, cacheSyncTimeout+time.Second, "readiness probe should return 200 once cache is synced")

		createExternalSecret(t, admin, ns)
		require.Eventually(t, func() bool {
			return observer.reconciled.Load() > 0
		}, 30*time.Second, time.Second, "ExternalSecret should be reconciled once cache is synced")
	})
}

// startEnvtest starts an API server with the ESO CRDs and stops it on cleanup.
func startEnvtest(t *testing.T) *rest.Config {
	t.Helper()
	env := &envtest.Environment{
		CRDDirectoryPaths: []string{filepath.Join("..", "..", "deploy", "crds")},
	}
	cfg, err := env.Start()
	require.NoError(t, err)
	t.Cleanup(func() {
		// The first Stop can fail due to
		// https://github.com/kubernetes-sigs/controller-runtime/issues/1571,
		// so retry with exponential backoff (up to ~4s).
		var stopErr error
		sleep := time.Millisecond
		for range 12 {
			if stopErr = env.Stop(); stopErr == nil {
				return
			}
			sleep *= 2
			time.Sleep(sleep)
		}
		t.Errorf("stopping envtest: %v", stopErr)
	})
	return cfg
}

// managerObserver exposes what the tests can observe of a running manager:
// where its health server listens, and how often its controller reconciled.
type managerObserver struct {
	healthBase string
	reconciled atomic.Int32
}

// startManager starts a manager impersonating the given service account.
func startManager(t *testing.T, cfg *rest.Config, serviceAccount string) *managerObserver {
	t.Helper()

	restrictedCfg := rest.CopyConfig(cfg)
	restrictedCfg.Impersonate = rest.ImpersonationConfig{
		UserName: "system:serviceaccount:external-secrets:" + serviceAccount,
	}

	addr, err := freeAddr()
	require.NoError(t, err)

	// Create manager with restricted credentials
	mgr, err := ctrl.NewManager(restrictedCfg, ctrl.Options{
		Scheme:                 scheme,
		Metrics:                server.Options{BindAddress: "0"},
		HealthProbeBindAddress: addr,
		// Each subtest registers a controller with the same name.
		Controller: config.Controller{SkipNameValidation: new(true)},
	})
	require.NoError(t, err)

	observer := &managerObserver{healthBase: "http://" + addr}

	// The controller makes the cache start an ExternalSecret informer
	// (LIST+WATCH), which cannot sync without RBAC.
	require.NoError(t, ctrl.NewControllerManagedBy(mgr).
		For(&esv1.ExternalSecret{}).
		Complete(reconcile.Func(func(_ context.Context, _ reconcile.Request) (reconcile.Result, error) {
			observer.reconciled.Add(1)
			return reconcile.Result{}, nil
		})))

	// Wire probes via the same helper used in production.
	require.NoError(t, setupHealthChecks(mgr))

	// Start manager
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { errCh <- mgr.Start(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-errCh:
			require.NoError(t, err, "manager returned an error")
		case <-time.After(30 * time.Second):
			t.Error("manager did not stop in time")
		}
	})

	// Wait for the HTTP server to come up.
	require.Eventually(t, func() bool {
		return getStatusNoFail(observer.healthBase+"/healthz") == http.StatusOK
	}, 15*time.Second, 200*time.Millisecond, "health probe server did not start in time")
	return observer
}

// grantRBAC lets the service account list and watch ExternalSecrets.
func grantRBAC(t *testing.T, admin client.Client, serviceAccount string) {
	t.Helper()
	ctx := context.Background()
	role := &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{Name: serviceAccount},
		Rules: []rbacv1.PolicyRule{{
			APIGroups: []string{"external-secrets.io"},
			Resources: []string{"externalsecrets"},
			Verbs:     []string{"get", "list", "watch"},
		}},
	}
	binding := &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: serviceAccount},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: role.Name},
		Subjects: []rbacv1.Subject{{
			Kind:      rbacv1.ServiceAccountKind,
			Name:      serviceAccount,
			Namespace: "external-secrets",
		}},
	}
	for _, obj := range []client.Object{role, binding} {
		require.NoError(t, admin.Create(ctx, obj))
		t.Cleanup(func() { _ = admin.Delete(context.Background(), obj) })
	}
}

func createNamespace(t *testing.T, admin client.Client) string {
	t.Helper()
	ns := &v1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "cache-sync-test-"}}
	require.NoError(t, admin.Create(context.Background(), ns))
	t.Cleanup(func() { _ = admin.Delete(context.Background(), ns) })
	return ns.Name
}

func createExternalSecret(t *testing.T, admin client.Client, namespace string) {
	t.Helper()
	es := &esv1.ExternalSecret{
		ObjectMeta: metav1.ObjectMeta{Name: "test-es", Namespace: namespace},
		Spec: esv1.ExternalSecretSpec{
			RefreshInterval: &metav1.Duration{Duration: 2 * time.Second},
			Target:          esv1.ExternalSecretTarget{Name: "test-secret"},
		},
	}
	require.NoError(t, admin.Create(context.Background(), es))
}

// probeClient times out above cacheSyncTimeout, so a /readyz call that blocks
// in WaitForCacheSync still returns its status code.
var probeClient = &http.Client{Timeout: cacheSyncTimeout + 3*time.Second}

// getStatus returns the status code for url and fails the test on transport errors.
func getStatus(t *testing.T, url string) int {
	t.Helper()
	resp, err := probeClient.Get(url)
	require.NoError(t, err)
	_ = resp.Body.Close()
	return resp.StatusCode
}

// getStatusNoFail returns the status code for url, or 0 on transport errors.
func getStatusNoFail(url string) int {
	resp, err := probeClient.Get(url)
	if err != nil {
		return 0
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// freeAddr returns a host:port string with an OS-assigned free TCP port.
// The listener is closed immediately; there is a small TOCTOU race that is
// acceptable for tests.
func freeAddr() (string, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", fmt.Errorf("error while finding a free port: %w", err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr, nil
}
