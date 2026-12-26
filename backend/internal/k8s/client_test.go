package k8s

import (
	"context"
	"errors"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestResolveTrackTag(t *testing.T) {
	tests := []struct {
		name          string
		workloadAnns  map[string]string
		podAnns       map[string]string
		containerName string
		want          string
		wantNil       bool
	}{
		{
			name:          "no annotations returns nil",
			workloadAnns:  map[string]string{"container-updater.enable": "true"},
			podAnns:       nil,
			containerName: "n8n",
			wantNil:       true,
		},
		{
			name:          "whitespace only returns nil",
			workloadAnns:  map[string]string{"container-updater.track-tag": "   "},
			podAnns:       map[string]string{"container-updater.n8n.track-tag": "\t"},
			containerName: "n8n",
			wantNil:       true,
		},
		{
			name:          "workload-level track-tag",
			workloadAnns:  map[string]string{"container-updater.track-tag": " stable "},
			containerName: "n8n",
			want:          "stable",
		},
		{
			name:          "pod template fallback when workload annotation absent",
			workloadAnns:  map[string]string{"container-updater.enable": "true"},
			podAnns:       map[string]string{"container-updater.track-tag": "stable"},
			containerName: "matterbridge",
			want:          "stable",
		},
		{
			name: "per-container annotation overrides workload-level in multi-container pod",
			workloadAnns: map[string]string{
				"container-updater.track-tag":           "stable",
				"container-updater.wireguard.track-tag": "latest",
			},
			containerName: "wireguard",
			want:          "latest",
		},
		{
			name: "second container in multi-container pod inherits workload-level",
			workloadAnns: map[string]string{
				"container-updater.track-tag":           "stable",
				"container-updater.wireguard.track-tag": "latest",
			},
			containerName: "wg-portal",
			want:          "stable",
		},
		{
			name:         "per-container pod annotation overrides workload-level generic",
			workloadAnns: map[string]string{"container-updater.track-tag": "stable"},
			podAnns:      map[string]string{"container-updater.wireguard.track-tag": "latest"},
			containerName: "wireguard",
			want:         "latest",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := resolveTrackTag(tt.workloadAnns, tt.podAnns, tt.containerName)
			if tt.wantNil {
				if got != nil {
					t.Errorf("resolveTrackTag() = %q, want nil", *got)
				}
				return
			}
			if got == nil || *got != tt.want {
				t.Errorf("resolveTrackTag() = %v, want %q", got, tt.want)
			}
		})
	}
}

func TestListMonitoredWorkloads_FiltersDisabledAndReturnsErrorOnAPIFailure(t *testing.T) {
	enabledDeploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "enabled-app",
			Namespace:   "default",
			Annotations: map[string]string{"container-updater.enable": "true"},
		},
		Spec: appsv1.DeploymentSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{Name: "app", Image: "nginx:1.27.0"},
					},
				},
			},
		},
	}
	disabledDeploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "timemachine-samba",
			Namespace:   "timemachine",
			Annotations: map[string]string{"container-updater.enable": "false"},
		},
		Spec: appsv1.DeploymentSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{Name: "samba", Image: "dperson/samba:latest"},
					},
				},
			},
		},
	}

	cs := fake.NewSimpleClientset(enabledDeploy, disabledDeploy)
	kClient := &K8sClient{clientset: cs}

	workloads, err := kClient.ListMonitoredWorkloads(context.Background())
	if err != nil {
		t.Fatalf("ListMonitoredWorkloads failed: %v", err)
	}
	if len(workloads) != 1 {
		t.Fatalf("got %d workloads, want 1", len(workloads))
	}
	if workloads[0].ID != "k8s:default:deploy:enabled-app:app" || !workloads[0].Active {
		t.Fatalf("unexpected workload: %+v", workloads[0])
	}

	// Simulate transient Kubernetes API failure on statefulsets list
	cs.PrependReactor("list", "statefulsets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("apiserver temporarily unavailable")
	})

	if _, err := kClient.ListMonitoredWorkloads(context.Background()); err == nil {
		t.Fatalf("expected ListMonitoredWorkloads to return error when StatefulSets list fails")
	}
}
