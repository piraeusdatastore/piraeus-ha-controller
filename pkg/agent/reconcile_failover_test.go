package agent_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/events"

	"github.com/piraeusdatastore/piraeus-ha-controller/pkg/agent"
	"github.com/piraeusdatastore/piraeus-ha-controller/pkg/metadata"
)

func consumerPod(node string, phase corev1.PodPhase) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "app-0",
			Namespace: "default",
			UID:       "pod-uid",
			OwnerReferences: []metav1.OwnerReference{
				{APIVersion: "apps/v1", Kind: "StatefulSet", Name: "app", UID: "sts-uid"},
			},
		},
		Spec: corev1.PodSpec{
			NodeName: node,
			Volumes: []corev1.Volume{{
				Name:         "data",
				VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "data"}},
			}},
		},
		Status: corev1.PodStatus{Phase: phase},
	}
}

func TestFailoverReconcilerAttachment(t *testing.T) {
	const (
		localNode = "node-a"
		peerNode  = "node-b"
	)

	for _, tc := range []struct {
		name      string
		pod       *corev1.Pod
		peerReady bool
		failOver  bool
	}{
		{
			name:      "running pod on ready node",
			pod:       consumerPod(peerNode, corev1.PodRunning),
			peerReady: true,
			failOver:  true,
		},
		{
			name:     "running pod on not ready node",
			pod:      consumerPod(peerNode, corev1.PodRunning),
			failOver: true,
		},
		{
			name:      "pending pod on ready node",
			pod:       consumerPod(peerNode, corev1.PodPending),
			peerReady: true,
		},
		{
			name:     "pending pod on not ready node",
			pod:      consumerPod(peerNode, corev1.PodPending),
			failOver: true,
		},
		{
			name: "running pod exempt per annotation",
			pod: func() *corev1.Pod {
				pod := consumerPod(peerNode, corev1.PodRunning)
				pod.Annotations = map[string]string{metadata.AnnotationIgnoreFailOver: ""}
				return pod
			}(),
			peerReady: true,
		},
		{
			name: "running pod without owner",
			pod: func() *corev1.Pod {
				pod := consumerPod(peerNode, corev1.PodRunning)
				pod.OwnerReferences = nil
				return pod
			}(),
			peerReady: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()

			readyStatus := corev1.ConditionFalse
			if tc.peerReady {
				readyStatus = corev1.ConditionTrue
			}

			node := &corev1.Node{
				ObjectMeta: metav1.ObjectMeta{Name: peerNode},
				Status: corev1.NodeStatus{
					Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: readyStatus}},
				},
			}
			pv := &corev1.PersistentVolume{
				ObjectMeta: metav1.ObjectMeta{Name: "pvc-1"},
				Spec: corev1.PersistentVolumeSpec{
					ClaimRef: &corev1.ObjectReference{Namespace: "default", Name: "data"},
				},
			}
			va := &storagev1.VolumeAttachment{
				ObjectMeta: metav1.ObjectMeta{Name: "va-node-b", UID: "va-uid"},
				Spec: storagev1.VolumeAttachmentSpec{
					NodeName: peerNode,
					Source:   storagev1.VolumeAttachmentSource{PersistentVolumeName: &pv.Name},
				},
			}

			client := fake.NewClientset([]runtime.Object{node, va, tc.pod}...)
			// Without pods/eviction, Evict falls back to deleting the pod.
			client.Resources = []*metav1.APIResourceList{{
				GroupVersion: "v1",
				APIResources: []metav1.APIResource{{Name: "pods"}},
			}}

			res := &agent.DrbdResource{
				Name: pv.Name,
				State: agent.DrbdResourceState{
					Name:        pv.Name,
					Devices:     []agent.DrbdDevice{{Quorum: true}},
					Connections: []agent.DrbdConnection{{Name: peerNode, PeerRole: "Secondary", ConnectionState: "Connecting"}},
				},
			}
			res.Config.Options.Quorum = agent.QuorumMajority

			reconciler := agent.NewFailoverReconciler(&agent.Options{NodeName: localNode, FailOverUnsafePods: true}, client, nil)
			req := &agent.ReconcileRequest{
				RefTime:     time.Now(),
				Resource:    res,
				Volume:      pv,
				Pods:        []*corev1.Pod{tc.pod},
				Attachments: []*storagev1.VolumeAttachment{va},
				Nodes:       []*corev1.Node{node},
			}

			err := reconciler.RunForResource(ctx, req, events.NewFakeRecorder(10))
			assert.NoError(t, err)

			_, err = client.CoreV1().Pods(tc.pod.Namespace).Get(ctx, tc.pod.Name, metav1.GetOptions{})
			assert.Equal(t, tc.failOver, errors.IsNotFound(err), "pod deleted")

			_, err = client.StorageV1().VolumeAttachments().Get(ctx, va.Name, metav1.GetOptions{})
			assert.Equal(t, tc.failOver, errors.IsNotFound(err), "volume attachment deleted")
		})
	}
}
