//go:build e2e

package harness

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Kubernetes names and selectors used by the suite. The selectors come from
// deploy/helm/service/templates/_helpers.tpl (app.kubernetes.io/name=<service>)
// and are centralized here so a chart change touches one file.
const (
	Namespace      = "rm"
	InfraNamespace = "rm-infra"
	ObsNamespace   = "rm-obs"

	SelectorWorker   = "app.kubernetes.io/name=worker"
	SelectorRelay    = "app.kubernetes.io/name=relay"
	SelectorGateway  = "app.kubernetes.io/name=gateway"
	SelectorValkey   = "app.kubernetes.io/name=valkey"
	SelectorRedpanda = "app.kubernetes.io/name=redpanda"
)

// Kube runs kubectl and make against the local kind cluster.
type Kube struct {
	Kubectl string
}

// Run executes kubectl with args and returns its combined output.
func (k *Kube) Run(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, k.Kubectl, args...)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("kubectl %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(out.String()))
	}
	return out.String(), nil
}

// Exec runs a command inside pod (first container).
func (k *Kube) Exec(ctx context.Context, namespace, pod string, args ...string) (string, error) {
	full := append([]string{"-n", namespace, "exec", pod, "--"}, args...)
	return k.Run(ctx, full...)
}

// ExecIn runs a command inside a specific container of pod.
func (k *Kube) ExecIn(ctx context.Context, namespace, pod, container string, args ...string) (string, error) {
	full := append([]string{"-n", namespace, "exec", pod, "-c", container, "--"}, args...)
	return k.Run(ctx, full...)
}

// Make runs a Makefile target from the repository root.
func (k *Kube) Make(ctx context.Context, target string) (string, error) {
	root, err := RepoRoot()
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, "make", target)
	cmd.Dir = root
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("make %s: %w: %s", target, err, strings.TrimSpace(out.String()))
	}
	return out.String(), nil
}

// PodsByLabel lists the pod names matching selector in namespace.
func (k *Kube) PodsByLabel(ctx context.Context, namespace, selector string) ([]string, error) {
	out, err := k.Run(ctx, "-n", namespace, "get", "pods", "-l", selector,
		"-o", "jsonpath={.items[*].metadata.name}")
	if err != nil {
		return nil, err
	}
	return strings.Fields(out), nil
}

// FirstPod returns the first pod matching selector.
func (k *Kube) FirstPod(ctx context.Context, namespace, selector string) (string, error) {
	pods, err := k.PodsByLabel(ctx, namespace, selector)
	if err != nil {
		return "", err
	}
	if len(pods) == 0 {
		return "", fmt.Errorf("no pod with selector %q in %s", selector, namespace)
	}
	return pods[0], nil
}

// WaitRollout waits for a resource ("deployment/valkey", "statefulset/gateway")
// to finish its rollout.
func (k *Kube) WaitRollout(ctx context.Context, namespace, resource string, timeout time.Duration) error {
	return Eventually(ctx, timeout, 2*time.Second, func() error {
		stepCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		_, err := k.Run(stepCtx, "-n", namespace, "rollout", "status", resource, "--timeout=5s")
		return err
	})
}

// DeletePod deletes pod and does not wait for it to disappear.
func (k *Kube) DeletePod(ctx context.Context, namespace, pod string) error {
	_, err := k.Run(ctx, "-n", namespace, "delete", "pod", pod, "--wait=false")
	return err
}

// PortForwardPod forwards localPort on the host to remotePort of pod.
func (k *Kube) PortForwardPod(ctx context.Context, pod string, localPort, remotePort int) (*PortForward, error) {
	return StartPortForward(ctx, k, Namespace, "pod/"+pod, localPort, remotePort)
}

// RepoRoot walks up from the working directory until it finds go.mod.
func RepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("getwd: %w", err)
	}
	for {
		if _, statErr := os.Stat(filepath.Join(dir, "go.mod")); statErr == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("repository root (go.mod) not found above %s", dir)
		}
		dir = parent
	}
}
