package agent

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/piraeusdatastore/piraeus-ha-controller/pkg/metadata"
)

func TestTaintNodeKeepsInputOnFailedUpdate(t *testing.T) {
	t.Parallel()

	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node1"}}
	client := fake.NewSimpleClientset(node.DeepCopy())
	client.PrependReactor("update", "nodes", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("etcdserver: request timed out")
	})

	taint := corev1.Taint{Key: metadata.NodeLostQuorumTaint, Effect: corev1.TaintEffectNoSchedule}

	tainted, err := TaintNode(context.Background(), client, node, taint, false)
	assert.Error(t, err)
	assert.False(t, tainted)
	assert.Empty(t, node.Spec.Taints)

	// A retry must still try to apply the taint.
	client.ReactionChain = client.ReactionChain[1:]
	tainted, err = TaintNode(context.Background(), client, node, taint, false)
	assert.NoError(t, err)
	assert.True(t, tainted)
}

func TestTaintNodeRetriesOnConflict(t *testing.T) {
	t.Parallel()

	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node1"}}
	client := fake.NewSimpleClientset(node.DeepCopy())
	conflicts := 0
	client.PrependReactor("update", "nodes", func(k8stesting.Action) (bool, runtime.Object, error) {
		if conflicts > 0 {
			return false, nil, nil
		}

		conflicts++

		return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "nodes"}, "node1", errors.New("stale resourceVersion"))
	})

	taint := corev1.Taint{Key: metadata.NodeLostQuorumTaint, Effect: corev1.TaintEffectNoSchedule}

	tainted, err := TaintNode(context.Background(), client, node, taint, false)
	assert.NoError(t, err)
	assert.True(t, tainted)
	assert.Empty(t, node.Spec.Taints)

	stored, err := client.CoreV1().Nodes().Get(context.Background(), "node1", metav1.GetOptions{})
	assert.NoError(t, err)
	assert.Len(t, stored.Spec.Taints, 1)
}

func TestTaintNodeConflictWithTaintAlreadyApplied(t *testing.T) {
	t.Parallel()

	taint := corev1.Taint{Key: metadata.NodeLostQuorumTaint, Effect: corev1.TaintEffectNoSchedule}

	// The cached node misses the taint that another reconciler already applied.
	cached := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node1"}}
	current := cached.DeepCopy()
	current.Spec.Taints = []corev1.Taint{taint}
	client := fake.NewSimpleClientset(current)
	updates := 0
	client.PrependReactor("update", "nodes", func(k8stesting.Action) (bool, runtime.Object, error) {
		updates++

		return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "nodes"}, "node1", errors.New("stale resourceVersion"))
	})

	tainted, err := TaintNode(context.Background(), client, cached, taint, false)
	assert.NoError(t, err)
	assert.False(t, tainted)
	assert.Equal(t, 1, updates)
}
