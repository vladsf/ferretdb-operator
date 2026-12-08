/*
Copyright 2024.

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

package controller

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	ferretdbv1alpha1 "github.com/vladsf/ferretdb-operator/api/v1alpha1"
)

// clientObjectKey returns the namespaced name of the test PVC.
func clientObjectKey() types.NamespacedName {
	return types.NamespacedName{Name: "ferretdb-pvc-data", Namespace: "default"}
}

// newPVCScheme builds a scheme with the core and FerretDB types registered.
func newPVCScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(ferretdbv1alpha1.AddToScheme(scheme))
	return scheme
}

// newTestFerretDB returns a FerretDB CR with persistence enabled at the given size.
func newTestFerretDB(size string) *ferretdbv1alpha1.FerretDB {
	return &ferretdbv1alpha1.FerretDB{
		ObjectMeta: metav1.ObjectMeta{Name: "ferretdb-pvc", Namespace: "default"},
		Spec: ferretdbv1alpha1.FerretDBSpec{
			ContainerPort: 27017,
			Persistence: ferretdbv1alpha1.PersistenceSpec{
				Enabled: true,
				Size:    resource.MustParse(size),
			},
		},
	}
}

// TestReconcilePVCResize covers PVC size growth and shrink rejection. These
// rules cannot be exercised against envtest, which has no storage provisioner
// and forbids resizing claims that never bound.
func TestReconcilePVCResize(t *testing.T) {
	ctx := context.Background()

	t.Run("grows a bound claim", func(t *testing.T) {
		pvc := &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: "ferretdb-pvc-data", Namespace: "default"},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
				Resources: corev1.VolumeResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")},
				},
			},
			Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound},
		}
		c := fake.NewClientBuilder().
			WithScheme(newPVCScheme(t)).
			WithStatusSubresource(&corev1.PersistentVolumeClaim{}).
			WithObjects(pvc).
			Build()
		r := &FerretDBReconciler{Client: c, Scheme: c.Scheme()}

		if err := r.reconcilePVC(ctx, newTestFerretDB("2Gi")); err != nil {
			t.Fatalf("reconcilePVC() error = %v, want nil", err)
		}

		got := &corev1.PersistentVolumeClaim{}
		if err := c.Get(ctx, clientObjectKey(), got); err != nil {
			t.Fatalf("failed to get PVC: %v", err)
		}
		size := got.Spec.Resources.Requests[corev1.ResourceStorage]
		if size.Cmp(resource.MustParse("2Gi")) != 0 {
			t.Errorf("PVC size = %s, want 2Gi", size.String())
		}
	})

	t.Run("rejects shrinking a bound claim", func(t *testing.T) {
		pvc := &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: "ferretdb-pvc-data", Namespace: "default"},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
				Resources: corev1.VolumeResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("2Gi")},
				},
			},
			Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound},
		}
		c := fake.NewClientBuilder().
			WithScheme(newPVCScheme(t)).
			WithStatusSubresource(&corev1.PersistentVolumeClaim{}).
			WithObjects(pvc).
			Build()
		r := &FerretDBReconciler{Client: c, Scheme: c.Scheme()}

		err := r.reconcilePVC(ctx, newTestFerretDB("1Gi"))
		if err == nil {
			t.Fatal("reconcilePVC() error = nil, want shrink error")
		}

		got := &corev1.PersistentVolumeClaim{}
		if err := c.Get(ctx, clientObjectKey(), got); err != nil {
			t.Fatalf("failed to get PVC: %v", err)
		}
		size := got.Spec.Resources.Requests[corev1.ResourceStorage]
		if size.Cmp(resource.MustParse("2Gi")) != 0 {
			t.Errorf("PVC size = %s, want unchanged 2Gi", size.String())
		}
	})

	t.Run("skips size update for an unbound claim", func(t *testing.T) {
		pvc := &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: "ferretdb-pvc-data", Namespace: "default"},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
				Resources: corev1.VolumeResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")},
				},
			},
			Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimPending},
		}
		c := fake.NewClientBuilder().
			WithScheme(newPVCScheme(t)).
			WithStatusSubresource(&corev1.PersistentVolumeClaim{}).
			WithObjects(pvc).
			Build()
		r := &FerretDBReconciler{Client: c, Scheme: c.Scheme()}

		// Unbound claim specs are immutable; the reconcile must not error even
		// though the requested size differs.
		if err := r.reconcilePVC(ctx, newTestFerretDB("3Gi")); err != nil {
			t.Fatalf("reconcilePVC() error = %v, want nil", err)
		}

		got := &corev1.PersistentVolumeClaim{}
		if err := c.Get(ctx, clientObjectKey(), got); err != nil {
			t.Fatalf("failed to get PVC: %v", err)
		}
		size := got.Spec.Resources.Requests[corev1.ResourceStorage]
		if size.Cmp(resource.MustParse("1Gi")) != 0 {
			t.Errorf("PVC size = %s, want unchanged 1Gi", size.String())
		}
	})
}
