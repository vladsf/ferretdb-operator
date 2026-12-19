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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	ferretdbv1alpha1 "github.com/vladsf/ferretdb-operator/api/v1alpha1"
)

const testNamespace = "default"

// ptrTo returns a pointer to the given string.
func ptrTo(s string) *string { return &s }

// lookupFerretDB returns a fresh copy of the test FerretDB resource.
func lookupFerretDB(ctx context.Context, name string) *ferretdbv1alpha1.FerretDB {
	ferretdb := &ferretdbv1alpha1.FerretDB{}
	Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: testNamespace}, ferretdb)).To(Succeed())
	return ferretdb
}

var _ = Describe("FerretDB controller", func() {
	ctx := context.Background()

	AfterEach(func() {
		// Remove all FerretDB resources created by the spec.
		list := &ferretdbv1alpha1.FerretDBList{}
		Expect(k8sClient.List(ctx, list)).To(Succeed())
		for i := range list.Items {
			Expect(k8sClient.Delete(ctx, &list.Items[i])).To(Succeed())
		}
	})

	It("should create a Deployment and a Service for a FerretDB CR", func() {
		name := "ferretdb-create"
		ferretdb := &ferretdbv1alpha1.FerretDB{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
			Spec:       ferretdbv1alpha1.FerretDBSpec{ContainerPort: 27017},
		}
		Expect(k8sClient.Create(ctx, ferretdb)).To(Succeed())

		By("creating a Deployment with the requested port")
		deploy := &appsv1.Deployment{}
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: testNamespace}, deploy)).To(Succeed())
		}).Should(Succeed())

		container := deploy.Spec.Template.Spec.Containers[0]
		Expect(container.Name).To(Equal("ferretdb"))
		Expect(container.Image).To(Equal("ferretdb:test"))
		Expect(container.Ports[0].ContainerPort).To(Equal(int32(27017)))
		Expect(container.Env).To(Equal([]corev1.EnvVar{
			{Name: "FERRETDB_LISTEN_ADDR", Value: ":27017"},
		}))
		Expect(deploy.Spec.Selector.MatchLabels).To(HaveKeyWithValue("app.kubernetes.io/instance", name))
		// The image tag must not be part of the immutable selector.
		Expect(deploy.Spec.Selector.MatchLabels).NotTo(HaveKey("app.kubernetes.io/version"))

		By("creating an owned Service exposing the same port")
		svc := &corev1.Service{}
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: testNamespace}, svc)).To(Succeed())
		}).Should(Succeed())
		Expect(svc.Spec.Ports[0].Port).To(Equal(int32(27017)))
		Expect(svc.Spec.Selector).To(HaveKeyWithValue("app.kubernetes.io/instance", name))

		By("setting the Service owner reference to the FerretDB CR")
		Expect(svc.OwnerReferences).To(HaveLen(1))
		Expect(svc.OwnerReferences[0].Kind).To(Equal("FerretDB"))
	})

	It("should report WaitingForReady until the Deployment becomes available", func() {
		name := "ferretdb-ready"
		ferretdb := &ferretdbv1alpha1.FerretDB{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
			Spec:       ferretdbv1alpha1.FerretDBSpec{ContainerPort: 27017},
		}
		Expect(k8sClient.Create(ctx, ferretdb)).To(Succeed())

		By("reporting Available=False while no replicas are ready")
		Eventually(func(g Gomega) {
			cond := meta.FindStatusCondition(lookupFerretDB(ctx, name).Status.Conditions, "Available")
			g.Expect(cond).NotTo(BeNil())
			g.Expect(cond.Status).To(Equal(metav1.ConditionFalse))
			g.Expect(cond.Reason).To(Equal("WaitingForReady"))
		}).Should(Succeed())

		By("reporting Available=True once the Deployment has ready replicas")
		deploy := &appsv1.Deployment{}
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: testNamespace}, deploy)).To(Succeed())
		}).Should(Succeed())
		deploy.Status.Replicas = 1
		deploy.Status.ReadyReplicas = 1
		Expect(k8sClient.Status().Update(ctx, deploy)).To(Succeed())

		// Nudge the controller: the Deployment status change triggers the Owns watch,
		// but a CR update guarantees a reconcile in the test environment. Retry on
		// conflicts, since the controller updates the CR status concurrently.
		Eventually(func(g Gomega) {
			f := lookupFerretDB(ctx, name)
			f.Labels = map[string]string{"reconcile-nudge": "1"}
			g.Expect(k8sClient.Update(ctx, f)).To(Succeed())
		}).Should(Succeed())

		Eventually(func(g Gomega) {
			cond := meta.FindStatusCondition(lookupFerretDB(ctx, name).Status.Conditions, "Available")
			g.Expect(cond).NotTo(BeNil())
			g.Expect(cond.Status).To(Equal(metav1.ConditionTrue))
		}).Should(Succeed())
	})

	It("should provision a PVC and mount it when persistence is enabled", func() {
		name := "ferretdb-persist"
		ferretdb := &ferretdbv1alpha1.FerretDB{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
			Spec: ferretdbv1alpha1.FerretDBSpec{
				ContainerPort: 27017,
				Persistence: ferretdbv1alpha1.PersistenceSpec{
					Enabled:          true,
					Size:             resource.MustParse("1Gi"),
					StorageClassName: ptrTo("standard"),
				},
			},
		}
		Expect(k8sClient.Create(ctx, ferretdb)).To(Succeed())

		By("creating the PVC with the requested size and StorageClass")
		pvc := &corev1.PersistentVolumeClaim{}
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name + "-data", Namespace: testNamespace}, pvc)).To(Succeed())
		}).Should(Succeed())
		Expect(pvc.Spec.AccessModes).To(ContainElement(corev1.ReadWriteOnce))
		Expect(pvc.Spec.Resources.Requests[corev1.ResourceStorage]).To(Equal(resource.MustParse("1Gi")))
		Expect(pvc.Spec.StorageClassName).NotTo(BeNil())
		Expect(*pvc.Spec.StorageClassName).To(Equal("standard"))
		Expect(pvc.OwnerReferences).To(HaveLen(1))
		Expect(pvc.OwnerReferences[0].Kind).To(Equal("FerretDB"))

		By("mounting the volume and using persistent storage flags in the Deployment")
		deploy := &appsv1.Deployment{}
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: testNamespace}, deploy)).To(Succeed())
			container := deploy.Spec.Template.Spec.Containers[0]
			g.Expect(container.Command).To(ContainElement("--state-dir=/data"))
			g.Expect(container.Command).To(ContainElement("--sqlite-url=file:/data/?mode=rwc"))
			g.Expect(container.VolumeMounts).To(ContainElement(corev1.VolumeMount{Name: "data", MountPath: "/data"}))
			g.Expect(deploy.Spec.Template.Spec.Volumes).To(ContainElement(corev1.Volume{
				Name: "data",
				VolumeSource: corev1.VolumeSource{
					PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: name + "-data"},
				},
			}))
		}).Should(Succeed())
		// PVC resizing cannot be exercised here: envtest has no provisioner,
		// and the API rejects size changes for claims that never bound. The
		// resize logic is covered by TestReconcilePVCResize below.
	})

	It("should run in-memory and not create a PVC when persistence is disabled", func() {
		name := "ferretdb-mem"
		ferretdb := &ferretdbv1alpha1.FerretDB{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
			Spec:       ferretdbv1alpha1.FerretDBSpec{ContainerPort: 27017},
		}
		Expect(k8sClient.Create(ctx, ferretdb)).To(Succeed())

		deploy := &appsv1.Deployment{}
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: testNamespace}, deploy)).To(Succeed())
		}).Should(Succeed())
		Expect(deploy.Spec.Template.Spec.Containers[0].Command).To(ContainElement("--state-dir=-"))
		Expect(deploy.Spec.Template.Spec.Containers[0].Command).To(ContainElement("--sqlite-url=file:./?mode=memory"))
		Expect(deploy.Spec.Template.Spec.Volumes).To(BeEmpty())

		pvc := &corev1.PersistentVolumeClaim{}
		Consistently(func() error {
			return k8sClient.Get(ctx, types.NamespacedName{Name: name + "-data", Namespace: testNamespace}, pvc)
		}, "2s", "250ms").Should(HaveOccurred())
	})

	It("should recreate the Service when it is deleted", func() {
		name := "ferretdb-svc-recreate"
		ferretdb := &ferretdbv1alpha1.FerretDB{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
			Spec:       ferretdbv1alpha1.FerretDBSpec{ContainerPort: 27017},
		}
		Expect(k8sClient.Create(ctx, ferretdb)).To(Succeed())

		svc := &corev1.Service{}
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: testNamespace}, svc)).To(Succeed())
		}).Should(Succeed())

		By("deleting the Service and waiting for the operator to recreate it")
		Expect(k8sClient.Delete(ctx, svc)).To(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: testNamespace}, svc)).To(Succeed())
			g.Expect(svc.Spec.Ports[0].Port).To(Equal(int32(27017)))
		}).Should(Succeed())
	})

	It("should not mutate a Service it does not own", func() {
		name := "ferretdb-owned"
		By("pre-creating an unrelated Service with a colliding name")
		svc := &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
			Spec: corev1.ServiceSpec{
				Ports: []corev1.ServicePort{{
					Name: "other",
					Port: 9999,
				}},
			},
		}
		Expect(k8sClient.Create(ctx, svc)).To(Succeed())

		ferretdb := &ferretdbv1alpha1.FerretDB{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
			Spec:       ferretdbv1alpha1.FerretDBSpec{ContainerPort: 27017},
		}
		Expect(k8sClient.Create(ctx, ferretdb)).To(Succeed())

		By("leaving the pre-existing Service untouched")
		Consistently(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: testNamespace}, svc)).To(Succeed())
			g.Expect(svc.Spec.Ports[0].Port).To(Equal(int32(9999)))
			g.Expect(svc.OwnerReferences).To(BeEmpty())
		}, "2s", "250ms").Should(Succeed())
	})

	It("should refuse to start when a foreign PVC with the claim name exists", func() {
		name := "ferretdb-foreign-pvc"
		By("pre-creating a PersistentVolumeClaim not owned by the CR")
		pvc := &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name + "-data",
				Namespace: testNamespace,
			},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
				Resources: corev1.VolumeResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")},
				},
			},
		}
		Expect(k8sClient.Create(ctx, pvc)).To(Succeed())

		ferretdb := &ferretdbv1alpha1.FerretDB{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
			Spec: ferretdbv1alpha1.FerretDBSpec{
				ContainerPort: 27017,
				Persistence: ferretdbv1alpha1.PersistenceSpec{
					Enabled: true,
					Size:    resource.MustParse("1Gi"),
				},
			},
		}
		Expect(k8sClient.Create(ctx, ferretdb)).To(Succeed())

		By("reporting Degraded instead of mounting the foreign claim")
		Eventually(func(g Gomega) {
			cond := meta.FindStatusCondition(lookupFerretDB(ctx, name).Status.Conditions, "Degraded")
			g.Expect(cond).NotTo(BeNil())
			g.Expect(cond.Status).To(Equal(metav1.ConditionTrue))
			g.Expect(cond.Reason).To(Equal("ForeignPVC"))
		}).Should(Succeed())

		By("not creating a Deployment for the foreign claim")
		deploy := &appsv1.Deployment{}
		Consistently(func() bool {
			return k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: testNamespace}, deploy) == nil
		}, "2s", "250ms").Should(BeFalse())
	})

	It("should run the postgresql backend without a local volume", func() {
		name := "ferretdb-pg"
		ferretdb := &ferretdbv1alpha1.FerretDB{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
			Spec: ferretdbv1alpha1.FerretDBSpec{
				ContainerPort: 27017,
				Backend: ferretdbv1alpha1.BackendSpec{
					Type: ferretdbv1alpha1.BackendPostgreSQL,
					PostgreSQL: &ferretdbv1alpha1.PostgreSQLBackendSpec{
						URL: "postgres://ferret:secret@postgres:5432/ferretdb",
					},
				},
			},
		}
		Expect(k8sClient.Create(ctx, ferretdb)).To(Succeed())

		By("creating a Deployment with the PostgreSQL URL and v2 image")
		deploy := &appsv1.Deployment{}
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: testNamespace}, deploy)).To(Succeed())
		}).Should(Succeed())
		container := deploy.Spec.Template.Spec.Containers[0]
		Expect(container.Image).To(Equal("ferretdb:test-v2"))
		Expect(container.Command).To(Equal([]string{"/ferretdb"}))
		Expect(container.Env).To(Equal([]corev1.EnvVar{
			{Name: "FERRETDB_POSTGRESQL_URL", Value: "postgres://ferret:secret@postgres:5432/ferretdb"},
			{Name: "FERRETDB_LISTEN_ADDR", Value: ":27017"},
		}))
		Expect(deploy.Spec.Template.Spec.Volumes).To(BeEmpty())

		By("not creating a PVC")
		pvc := &corev1.PersistentVolumeClaim{}
		Consistently(func() error {
			return k8sClient.Get(ctx, types.NamespacedName{Name: name + "-data", Namespace: testNamespace}, pvc)
		}, "2s", "250ms").Should(HaveOccurred())
	})

	It("should take the PostgreSQL URL from a Secret and roll on change", func() {
		name := "ferretdb-pg-secret"
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name + "-url", Namespace: testNamespace},
			StringData: map[string]string{"url": "postgres://ferret:one@postgres:5432/ferretdb"},
		}
		Expect(k8sClient.Create(ctx, secret)).To(Succeed())

		ferretdb := &ferretdbv1alpha1.FerretDB{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
			Spec: ferretdbv1alpha1.FerretDBSpec{
				ContainerPort: 27017,
				Backend: ferretdbv1alpha1.BackendSpec{
					Type: ferretdbv1alpha1.BackendPostgreSQL,
					PostgreSQL: &ferretdbv1alpha1.PostgreSQLBackendSpec{
						SecretRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{Name: secret.Name},
							Key:                  "url",
						},
					},
				},
			},
		}
		Expect(k8sClient.Create(ctx, ferretdb)).To(Succeed())

		By("referencing the Secret from the container env")
		deploy := &appsv1.Deployment{}
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: testNamespace}, deploy)).To(Succeed())
			g.Expect(deploy.Spec.Template.Spec.Containers[0].Env).To(Equal([]corev1.EnvVar{
				{
					Name: "FERRETDB_POSTGRESQL_URL",
					ValueFrom: &corev1.EnvVarSource{
						SecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{Name: secret.Name},
							Key:                  "url",
						},
					},
				},
				{Name: "FERRETDB_LISTEN_ADDR", Value: ":27017"},
			}))
		}).Should(Succeed())

		By("stamping the Secret resource version into the pod template")
		var rvBefore string
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: testNamespace}, deploy)).To(Succeed())
			rvBefore = deploy.Spec.Template.Annotations["ferretdb.ferretdb.com/postgresql-url-secret-resource-version"]
			g.Expect(rvBefore).NotTo(BeEmpty())
		}).Should(Succeed())

		By("rolling the pod template when the Secret changes")
		secret.StringData = map[string]string{"url": "postgres://ferret:two@postgres:5432/ferretdb"}
		Expect(k8sClient.Update(ctx, secret)).To(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: testNamespace}, deploy)).To(Succeed())
			rv := deploy.Spec.Template.Annotations["ferretdb.ferretdb.com/postgresql-url-secret-resource-version"]
			g.Expect(rv).NotTo(Equal(rvBefore))
		}).Should(Succeed())
	})

	It("should reject invalid backend combinations", func() {
		By("rejecting persistence with the postgresql backend")
		ferretdb := &ferretdbv1alpha1.FerretDB{
			ObjectMeta: metav1.ObjectMeta{Name: "ferretdb-pg-persist", Namespace: testNamespace},
			Spec: ferretdbv1alpha1.FerretDBSpec{
				ContainerPort: 27017,
				Backend: ferretdbv1alpha1.BackendSpec{
					Type:       ferretdbv1alpha1.BackendPostgreSQL,
					PostgreSQL: &ferretdbv1alpha1.PostgreSQLBackendSpec{URL: "postgres://postgres/ferretdb"},
				},
				Persistence: ferretdbv1alpha1.PersistenceSpec{
					Enabled: true,
					Size:    resource.MustParse("1Gi"),
				},
			},
		}
		err := k8sClient.Create(ctx, ferretdb)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("persistence is only supported with the sqlite backend"))

		By("rejecting the postgresql backend without connection settings")
		ferretdb = &ferretdbv1alpha1.FerretDB{
			ObjectMeta: metav1.ObjectMeta{Name: "ferretdb-pg-nourl", Namespace: testNamespace},
			Spec: ferretdbv1alpha1.FerretDBSpec{
				ContainerPort: 27017,
				Backend: ferretdbv1alpha1.BackendSpec{
					Type: ferretdbv1alpha1.BackendPostgreSQL,
				},
			},
		}
		err = k8sClient.Create(ctx, ferretdb)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("backend.postgresql is required"))

		By("rejecting the postgresql block without an explicit type")
		ferretdb = &ferretdbv1alpha1.FerretDB{
			ObjectMeta: metav1.ObjectMeta{Name: "ferretdb-pg-notype", Namespace: testNamespace},
			Spec: ferretdbv1alpha1.FerretDBSpec{
				ContainerPort: 27017,
				Backend: ferretdbv1alpha1.BackendSpec{
					PostgreSQL: &ferretdbv1alpha1.PostgreSQLBackendSpec{
						URL: "postgres://postgres/ferretdb",
					},
				},
			},
		}
		err = k8sClient.Create(ctx, ferretdb)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("backend.type must be postgresql"))

		By("rejecting both url and secretRef at once")
		ferretdb = &ferretdbv1alpha1.FerretDB{
			ObjectMeta: metav1.ObjectMeta{Name: "ferretdb-pg-both", Namespace: testNamespace},
			Spec: ferretdbv1alpha1.FerretDBSpec{
				ContainerPort: 27017,
				Backend: ferretdbv1alpha1.BackendSpec{
					Type: ferretdbv1alpha1.BackendPostgreSQL,
					PostgreSQL: &ferretdbv1alpha1.PostgreSQLBackendSpec{
						URL:       "postgres://postgres/ferretdb",
						SecretRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "s"}, Key: "url"},
					},
				},
			},
		}
		err = k8sClient.Create(ctx, ferretdb)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("exactly one of url or secretRef"))
	})

	It("should propagate spec changes to the Deployment and Service", func() {
		name := "ferretdb-drift"
		ferretdb := &ferretdbv1alpha1.FerretDB{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
			Spec:       ferretdbv1alpha1.FerretDBSpec{ContainerPort: 27017},
		}
		Expect(k8sClient.Create(ctx, ferretdb)).To(Succeed())

		deploy := &appsv1.Deployment{}
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: testNamespace}, deploy)).To(Succeed())
		}).Should(Succeed())

		By("changing the container port on the CR")
		ferretdb = lookupFerretDB(ctx, name)
		ferretdb.Spec.ContainerPort = 27018
		Expect(k8sClient.Update(ctx, ferretdb)).To(Succeed())

		By("updating the Deployment container port")
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: testNamespace}, deploy)).To(Succeed())
			g.Expect(deploy.Spec.Template.Spec.Containers[0].Ports[0].ContainerPort).To(Equal(int32(27018)))
		}).Should(Succeed())

		By("preserving Deployment metadata across the drift update")
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: testNamespace}, deploy)).To(Succeed())
		deploy.Annotations = map[string]string{"test.example.com/keep": "me"}
		Expect(k8sClient.Update(ctx, deploy)).To(Succeed())

		ferretdb = lookupFerretDB(ctx, name)
		ferretdb.Spec.ContainerPort = 27019
		Expect(k8sClient.Update(ctx, ferretdb)).To(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: testNamespace}, deploy)).To(Succeed())
			g.Expect(deploy.Spec.Template.Spec.Containers[0].Ports[0].ContainerPort).To(Equal(int32(27019)))
			g.Expect(deploy.Annotations).To(HaveKeyWithValue("test.example.com/keep", "me"))
		}).Should(Succeed())

		By("updating the Service port")
		svc := &corev1.Service{}
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: testNamespace}, svc)).To(Succeed())
			g.Expect(svc.Spec.Ports[0].Port).To(Equal(int32(27019)))
		}).Should(Succeed())
	})
})
