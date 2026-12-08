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

// Package controller implements the reconciliation logic for the FerretDB
// custom resource.
package controller

import (
	"context"
	"fmt"
	"maps"
	"os"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	ferretdbv1alpha1 "github.com/vladsf/ferretdb-operator/api/v1alpha1"
)

const ferretdbFinalizer = "ferretdb.ferretdb.com/finalizer"

const (
	// dataVolumeName is the name of the persistent volume mounted into the
	// FerretDB container when persistence is enabled.
	dataVolumeName = "data"
	// dataDir is the mount path of the persistent volume and the directory
	// FerretDB uses to store its state and SQLite data files.
	dataDir = "/data"
)

// Definitions to manage status conditions
const (
	// typeAvailableFerretDB represents the status of the Deployment reconciliation
	typeAvailableFerretDB = "Available"
	// typeDegradedFerretDB represents the status used when the custom resource is deleted and the finalizer operations are must to occur.
	typeDegradedFerretDB = "Degraded"
)

// FerretDBReconciler reconciles a FerretDB object
type FerretDBReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder record.EventRecorder
}

// The following markers are used to generate the rules permissions (RBAC) on config/rbac using controller-gen
// when the command <make manifests> is executed.
// To know more about markers see: https://book.kubebuilder.io/reference/markers.html

//+kubebuilder:rbac:groups=ferretdb.ferretdb.com,resources=ferretdbs,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=ferretdb.ferretdb.com,resources=ferretdbs/status,verbs=get;update;patch
//+kubebuilder:rbac:groups=ferretdb.ferretdb.com,resources=ferretdbs/finalizers,verbs=update
//+kubebuilder:rbac:groups=core,resources=events,verbs=create;patch
//+kubebuilder:rbac:groups=core,resources=services,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=core,resources=persistentvolumeclaims,verbs=get;list;watch;create;update;patch
//+kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=core,resources=pods,verbs=get;list;watch

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
// It is essential for the controller's reconciliation loop to be idempotent. By following the Operator
// pattern you will create Controllers which provide a reconcile function
// responsible for synchronizing resources until the desired state is reached on the cluster.
// Breaking this recommendation goes against the design principles of controller-runtime.
// and may lead to unforeseen consequences such as resources becoming stuck and requiring manual intervention.
// For further info:
// - About Operator Pattern: https://kubernetes.io/docs/concepts/extend-kubernetes/operator/
// - About Controllers: https://kubernetes.io/docs/concepts/architecture/controller/
// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.16.3/pkg/reconcile
func (r *FerretDBReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := log.FromContext(ctx)

	// Fetch the FerretDB instance
	// The purpose is check if the Custom Resource for the Kind FerretDB
	// is applied on the cluster if not we return nil to stop the reconciliation
	ferretdb := &ferretdbv1alpha1.FerretDB{}
	err := r.Get(ctx, req.NamespacedName, ferretdb)
	if err != nil {
		if apierrors.IsNotFound(err) {
			// If the custom resource is not found then, it usually means that it was deleted or not created
			// In this way, we will stop the reconciliation
			log.Info("ferretdb resource not found. Ignoring since object must be deleted")
			return ctrl.Result{}, nil
		}
		// Error reading the object - requeue the request.
		log.Error(err, "Failed to get ferretdb")
		return ctrl.Result{}, err
	}

	// Let's just set the status as Unknown when no status are available
	if len(ferretdb.Status.Conditions) == 0 {
		meta.SetStatusCondition(&ferretdb.Status.Conditions, metav1.Condition{Type: typeAvailableFerretDB, Status: metav1.ConditionUnknown, Reason: "Reconciling", Message: "Starting reconciliation"})
		if err = r.Status().Update(ctx, ferretdb); err != nil {
			log.Error(err, "Failed to update FerretDB status")
			return ctrl.Result{}, err
		}

		// Let's re-fetch the ferretdb Custom Resource after update the status
		// so that we have the latest state of the resource on the cluster and we will avoid
		// raise the issue "the object has been modified, please apply
		// your changes to the latest version and try again" which would re-trigger the reconciliation
		// if we try to update it again in the following operations
		if err := r.Get(ctx, req.NamespacedName, ferretdb); err != nil {
			log.Error(err, "Failed to re-fetch ferretdb")
			return ctrl.Result{}, err
		}
	}

	// Let's add a finalizer. Then, we can define some operations which should
	// occurs before the custom resource to be deleted.
	// More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/finalizers
	if !controllerutil.ContainsFinalizer(ferretdb, ferretdbFinalizer) {
		log.Info("Adding Finalizer for FerretDB")
		controllerutil.AddFinalizer(ferretdb, ferretdbFinalizer)

		if err = r.Update(ctx, ferretdb); err != nil {
			log.Error(err, "Failed to update custom resource to add finalizer")
			return ctrl.Result{}, err
		}
	}

	// Check if the FerretDB instance is marked to be deleted, which is
	// indicated by the deletion timestamp being set.
	isFerretDBMarkedToBeDeleted := ferretdb.GetDeletionTimestamp() != nil
	if isFerretDBMarkedToBeDeleted {
		if controllerutil.ContainsFinalizer(ferretdb, ferretdbFinalizer) {
			log.Info("Performing Finalizer Operations for FerretDB before delete CR")

			// Let's add here an status "Downgrade" to define that this resource begin its process to be terminated.
			meta.SetStatusCondition(&ferretdb.Status.Conditions, metav1.Condition{Type: typeDegradedFerretDB,
				Status: metav1.ConditionUnknown, Reason: "Finalizing",
				Message: fmt.Sprintf("Performing finalizer operations for the custom resource: %s in namespace: %s", ferretdb.Name, ferretdb.Namespace)})

			if err := r.Status().Update(ctx, ferretdb); err != nil {
				log.Error(err, "Failed to update FerretDB status")
				return ctrl.Result{}, err
			}

			// Perform all operations required before remove the finalizer and allow
			// the Kubernetes API to remove the custom resource.
			r.doFinalizerOperationsForFerretDB(ferretdb)

			// TODO(user): If you add operations to the doFinalizerOperationsForFerretDB method
			// then you need to ensure that all worked fine before deleting and updating the Downgrade status
			// otherwise, you should requeue here.

			// Re-fetch the ferretdb Custom Resource before update the status
			// so that we have the latest state of the resource on the cluster and we will avoid
			// raise the issue "the object has been modified, please apply
			// your changes to the latest version and try again" which would re-trigger the reconciliation
			if err := r.Get(ctx, req.NamespacedName, ferretdb); err != nil {
				log.Error(err, "Failed to re-fetch ferretdb")
				return ctrl.Result{}, err
			}

			meta.SetStatusCondition(&ferretdb.Status.Conditions, metav1.Condition{Type: typeDegradedFerretDB,
				Status: metav1.ConditionTrue, Reason: "Finalizing",
				Message: fmt.Sprintf("Finalizer operations for custom resource %s name were successfully accomplished", ferretdb.Name)})

			if err := r.Status().Update(ctx, ferretdb); err != nil {
				log.Error(err, "Failed to update FerretDB status")
				return ctrl.Result{}, err
			}

			log.Info("Removing Finalizer for FerretDB after successfully perform the operations")
			controllerutil.RemoveFinalizer(ferretdb, ferretdbFinalizer)

			if err := r.Update(ctx, ferretdb); err != nil {
				log.Error(err, "Failed to remove finalizer for FerretDB")
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{}, nil
	}

	// Provision durable storage before the Deployment so the pod can mount it
	// as soon as it is scheduled.
	if err := r.reconcilePVC(ctx, ferretdb); err != nil {
		return ctrl.Result{}, err
	}

	// Check if the deployment already exists, if not create a new one
	found := &appsv1.Deployment{}
	err = r.Get(ctx, types.NamespacedName{Name: ferretdb.Name, Namespace: ferretdb.Namespace}, found)
	if err != nil && apierrors.IsNotFound(err) {
		// Define a new deployment
		dep, err := r.deploymentForFerretDB(ferretdb)
		if err != nil {
			log.Error(err, "Failed to define new Deployment resource for FerretDB")

			// The following implementation will update the status
			meta.SetStatusCondition(&ferretdb.Status.Conditions, metav1.Condition{Type: typeAvailableFerretDB,
				Status: metav1.ConditionFalse, Reason: "Reconciling",
				Message: fmt.Sprintf("Failed to create Deployment for the custom resource (%s): (%s)", ferretdb.Name, err)})

			if err := r.Status().Update(ctx, ferretdb); err != nil {
				log.Error(err, "Failed to update FerretDB status")
				return ctrl.Result{}, err
			}

			return ctrl.Result{}, err
		}

		log.Info("Creating a new Deployment",
			"Deployment.Namespace", dep.Namespace, "Deployment.Name", dep.Name)
		if err = r.Create(ctx, dep); err != nil {
			log.Error(err, "Failed to create new Deployment",
				"Deployment.Namespace", dep.Namespace, "Deployment.Name", dep.Name)
			return ctrl.Result{}, err
		}

		// Deployment created successfully; the Service is reconciled below and
		// readiness is re-evaluated once the Deployment watch reports progress.
	} else if err != nil {
		log.Error(err, "Failed to get Deployment")
		// Let's return the error for the reconciliation be re-trigged again
		return ctrl.Result{}, err
	} else if err := r.ensureDeploymentSpec(ctx, ferretdb, found); err != nil {
		// The Deployment exists: propagate any spec drift (e.g. a changed
		// containerPort) before evaluating readiness.
		return ctrl.Result{}, err
	}

	// Expose the FerretDB container through a Service owned by the CR.
	if err := r.reconcileService(ctx, ferretdb); err != nil {
		return ctrl.Result{}, err
	}

	// Re-check the Deployment to evaluate readiness. After a create the object
	// is not in the cache yet, so re-fetch; otherwise reuse the cached copy.
	if err := r.Get(ctx, types.NamespacedName{Name: ferretdb.Name, Namespace: ferretdb.Namespace}, found); err != nil {
		log.Error(err, "Failed to re-fetch Deployment for readiness check")
		return ctrl.Result{}, err
	}

	var cond metav1.Condition
	if found.Status.ReadyReplicas > 0 {
		cond = metav1.Condition{Type: typeAvailableFerretDB,
			Status: metav1.ConditionTrue, Reason: "Reconciling",
			Message: fmt.Sprintf("Deployment for custom resource (%s) has %d ready replicas", ferretdb.Name, found.Status.ReadyReplicas)}
	} else {
		cond = metav1.Condition{Type: typeAvailableFerretDB,
			Status: metav1.ConditionFalse, Reason: "WaitingForReady",
			Message: fmt.Sprintf("Waiting for Deployment (%s/%s) to become available", ferretdb.Namespace, ferretdb.Name)}
	}

	// Skip the status write when nothing changed, to avoid churning the resource.
	if existing := meta.FindStatusCondition(ferretdb.Status.Conditions, typeAvailableFerretDB); existing == nil ||
		existing.Status != cond.Status || existing.Reason != cond.Reason || existing.Message != cond.Message {
		meta.SetStatusCondition(&ferretdb.Status.Conditions, cond)
		if err := r.Status().Update(ctx, ferretdb); err != nil {
			log.Error(err, "Failed to update FerretDB status")
			return ctrl.Result{}, err
		}
	}

	// If the Deployment is not ready yet, poll again shortly; the Owns(Deployment)
	// watch will also trigger a reconcile as pod status changes.
	if found.Status.ReadyReplicas == 0 {
		return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
	}

	return ctrl.Result{}, nil
}

// ensureDeploymentSpec patches the existing Deployment when the desired state
// derived from the FerretDB CR differs, so that spec changes propagate.
func (r *FerretDBReconciler) ensureDeploymentSpec(
	ctx context.Context,
	ferretdb *ferretdbv1alpha1.FerretDB,
	found *appsv1.Deployment,
) error {
	log := log.FromContext(ctx)

	dep, err := r.deploymentForFerretDB(ferretdb)
	if err != nil {
		log.Error(err, "Failed to define desired Deployment resource for FerretDB")
		return err
	}

	foundContainer := &found.Spec.Template.Spec.Containers[0]
	desiredContainer := &dep.Spec.Template.Spec.Containers[0]
	if foundContainer.Image == desiredContainer.Image &&
		foundContainer.Command != nil && fmt.Sprint(foundContainer.Command) == fmt.Sprint(desiredContainer.Command) &&
		fmt.Sprint(foundContainer.Env) == fmt.Sprint(desiredContainer.Env) &&
		fmt.Sprint(foundContainer.Ports) == fmt.Sprint(desiredContainer.Ports) &&
		fmt.Sprint(foundContainer.VolumeMounts) == fmt.Sprint(desiredContainer.VolumeMounts) &&
		fmt.Sprint(foundContainer.SecurityContext) == fmt.Sprint(desiredContainer.SecurityContext) &&
		fmt.Sprint(found.Spec.Template.Spec.Volumes) == fmt.Sprint(dep.Spec.Template.Spec.Volumes) &&
		fmt.Sprint(found.Spec.Template.Spec.SecurityContext) == fmt.Sprint(dep.Spec.Template.Spec.SecurityContext) {
		return nil
	}

	log.Info("Updating Deployment to match FerretDB spec",
		"Deployment.Namespace", found.Namespace, "Deployment.Name", found.Name)
	// Update the existing object in place so that its metadata (labels,
	// annotations, owner reference) and ResourceVersion are preserved: the
	// write stays conflict-safe and does not clobber fields set by other
	// actors.
	found.Spec = *dep.Spec.DeepCopy()
	if err := r.Update(ctx, found); err != nil {
		log.Error(err, "Failed to update Deployment",
			"Deployment.Namespace", found.Namespace, "Deployment.Name", found.Name)
		return err
	}
	return nil
}

// reconcileService creates or updates the Service that exposes the FerretDB
// container. The Service is owned by the FerretDB CR so it is garbage-collected.
func (r *FerretDBReconciler) reconcileService(
	ctx context.Context,
	ferretdb *ferretdbv1alpha1.FerretDB,
) error {
	log := log.FromContext(ctx)

	selector := labelsForFerretDB(ferretdb.Name)

	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      ferretdb.Name,
			Namespace: ferretdb.Namespace,
		},
		Spec: corev1.ServiceSpec{
			Selector: selector,
			Ports: []corev1.ServicePort{{
				Name:       "ferretdb",
				Port:       ferretdb.Spec.ContainerPort,
				TargetPort: intstr.FromInt32(ferretdb.Spec.ContainerPort),
			}},
		},
	}
	if err := ctrl.SetControllerReference(ferretdb, svc, r.Scheme); err != nil {
		return err
	}

	found := &corev1.Service{}
	err := r.Get(ctx, types.NamespacedName{Name: ferretdb.Name, Namespace: ferretdb.Namespace}, found)
	switch {
	case err != nil && apierrors.IsNotFound(err):
		log.Info("Creating a new Service",
			"Service.Namespace", svc.Namespace, "Service.Name", svc.Name)
		return r.Create(ctx, svc)
	case err != nil:
		log.Error(err, "Failed to get Service")
		return err
	case !metav1.IsControlledBy(found, ferretdb):
		// A Service with the same name exists but was not created by this
		// controller. Never mutate resources we do not own.
		log.Info("Skipping Service update: not controlled by this FerretDB resource",
			"Service.Namespace", found.Namespace, "Service.Name", found.Name)
		return nil
	case found.Spec.Ports[0].Port != ferretdb.Spec.ContainerPort:
		found.Spec.Ports[0].Port = ferretdb.Spec.ContainerPort
		found.Spec.Ports[0].TargetPort = intstr.FromInt32(ferretdb.Spec.ContainerPort)
		log.Info("Updating Service to match FerretDB spec",
			"Service.Namespace", found.Namespace, "Service.Name", found.Name)
		return r.Update(ctx, found)
	}
	return nil
}

// finalizeFerretDB will perform the required operations before delete the CR.
func (r *FerretDBReconciler) doFinalizerOperationsForFerretDB(cr *ferretdbv1alpha1.FerretDB) {
	// TODO(user): Add the cleanup steps that the operator
	// needs to do before the CR can be deleted. Examples
	// of finalizers include performing backups and deleting
	// resources that are not owned by this CR, like a PVC.

	// Note: It is not recommended to use finalizers with the purpose of delete resources which are
	// created and managed in the reconciliation. These ones, such as the Deployment created on this reconcile,
	// are defined as depended of the custom resource. See that we use the method ctrl.SetControllerReference.
	// to set the ownerRef which means that the Deployment will be deleted by the Kubernetes API.
	// More info: https://kubernetes.io/docs/tasks/administer-cluster/use-cascading-deletion/

	// The following implementation will raise an event
	if r.Recorder != nil {
		r.Recorder.Event(cr, "Warning", "Deleting",
			fmt.Sprintf("Custom Resource %s is being deleted from the namespace %s",
				cr.Name,
				cr.Namespace))
	}
}

// deploymentForFerretDB returns a FerretDB Deployment object
func (r *FerretDBReconciler) deploymentForFerretDB(
	ferretdb *ferretdbv1alpha1.FerretDB) (*appsv1.Deployment, error) {
	ls := labelsForFerretDB(ferretdb.Name)
	podLabels := maps.Clone(ls)
	podLabels["app.kubernetes.io/version"] = imageTagForFerretDB()
	var replicas int32 = 1

	// Get the Operand image
	image, err := imageForFerretDB()
	if err != nil {
		return nil, err
	}

	// With persistence enabled, FerretDB stores its state and SQLite data
	// files on the mounted volume; otherwise it runs purely in-memory.
	command := []string{"/ferretdb", "--handler=sqlite", "--state-dir=-", "--sqlite-url=file:./?mode=memory"}
	var volumes []corev1.Volume
	var volumeMounts []corev1.VolumeMount
	if persistenceEnabled(ferretdb) {
		command = []string{"/ferretdb", "--handler=sqlite",
			"--state-dir=" + dataDir, "--sqlite-url=file:" + dataDir + "/?mode=rwc"}
		volumes = append(volumes, corev1.Volume{
			Name: dataVolumeName,
			VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
					ClaimName: dataPVCName(ferretdb),
				},
			},
		})
		volumeMounts = append(volumeMounts, corev1.VolumeMount{
			Name:      dataVolumeName,
			MountPath: dataDir,
		})
	}

	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      ferretdb.Name,
			Namespace: ferretdb.Namespace,
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{
				MatchLabels: ls,
			},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: podLabels,
				},
				Spec: corev1.PodSpec{
					// TODO(user): Uncomment the following code to configure the nodeAffinity expression
					// according to the platforms which are supported by your solution. It is considered
					// best practice to support multiple architectures. build your manager image using the
					// makefile target docker-buildx. Also, you can use docker manifest inspect <image>
					// to check what are the platforms supported.
					// More info: https://kubernetes.io/docs/concepts/scheduling-eviction/assign-pod-node/#node-affinity
					//Affinity: &corev1.Affinity{
					//	NodeAffinity: &corev1.NodeAffinity{
					//		RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
					//			NodeSelectorTerms: []corev1.NodeSelectorTerm{
					//				{
					//					MatchExpressions: []corev1.NodeSelectorRequirement{
					//						{
					//							Key:      "kubernetes.io/arch",
					//							Operator: "In",
					//							Values:   []string{"amd64", "arm64", "ppc64le", "s390x"},
					//						},
					//						{
					//							Key:      "kubernetes.io/os",
					//							Operator: "In",
					//							Values:   []string{"linux"},
					//						},
					//					},
					//				},
					//			},
					//		},
					//	},
					//},
					SecurityContext: &corev1.PodSecurityContext{
						// IMPORTANT: seccomProfile was introduced with Kubernetes 1.19
						// If you are looking for to produce solutions to be supported
						// on lower versions you must remove this option.
						SeccompProfile: &corev1.SeccompProfile{
							Type: corev1.SeccompProfileTypeRuntimeDefault,
						},
					},
					Containers: []corev1.Container{{
						Image:           image,
						Name:            "ferretdb",
						ImagePullPolicy: corev1.PullIfNotPresent,
						VolumeMounts:    volumeMounts,
						// Ensure restrictive context for the container
						// More info: https://kubernetes.io/docs/concepts/security/pod-security-standards/#restricted
						SecurityContext: &corev1.SecurityContext{
							AllowPrivilegeEscalation: &[]bool{false}[0],
							Capabilities: &corev1.Capabilities{
								Drop: []corev1.Capability{
									"ALL",
								},
							},
						},
						Ports: []corev1.ContainerPort{{
							ContainerPort: ferretdb.Spec.ContainerPort,
							Name:          "ferretdb",
						}},
						Env: []corev1.EnvVar{{
							Name:  "FERRETDB_LISTEN_ADDR",
							Value: fmt.Sprintf(":%d", ferretdb.Spec.ContainerPort),
						}},
						Command: command,
					}},
					Volumes: volumes,
				},
			},
		},
	}

	// Set the ownerRef for the Deployment
	// More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/owners-dependents/
	if err := ctrl.SetControllerReference(ferretdb, dep, r.Scheme); err != nil {
		return nil, err
	}
	return dep, nil
}

// labelsForFerretDB returns the labels for selecting the resources.
// These labels MUST remain stable: they are used in the immutable Deployment
// selector, so never derive them from mutable state such as the image tag.
// More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/common-labels/
func labelsForFerretDB(name string) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":       "FerretDB",
		"app.kubernetes.io/instance":   name,
		"app.kubernetes.io/part-of":    "ferretdb-operator",
		"app.kubernetes.io/created-by": "controller-manager",
	}
}

// imageForFerretDB gets the Operand image which is managed by this controller
// from the FERRETDB_IMAGE environment variable defined in the config/manager/manager.yaml
func imageForFerretDB() (string, error) {
	var imageEnvVar = "FERRETDB_IMAGE"
	image, found := os.LookupEnv(imageEnvVar)
	if !found {
		return "", fmt.Errorf("unable to find %s environment variable with the image", imageEnvVar)
	}
	return image, nil
}

// imageTagForFerretDB returns the tag portion of the operand image, falling
// back to the full image reference (and then "unknown") when no tag is present.
func imageTagForFerretDB() string {
	image, err := imageForFerretDB()
	if err != nil {
		return "unknown"
	}
	if idx := strings.LastIndex(image, ":"); idx != -1 && !strings.Contains(image[idx:], "/") {
		return image[idx+1:]
	}
	return image
}

// reconcilePVC creates the PersistentVolumeClaim backing FerretDB when
// persistence is enabled. The claim is owned by the CR so it is
// garbage-collected with it. On drift, the claim is only grown: shrinking a
// PVC is rejected because Kubernetes does not support it.
func (r *FerretDBReconciler) reconcilePVC(
	ctx context.Context,
	ferretdb *ferretdbv1alpha1.FerretDB,
) error {
	if !persistenceEnabled(ferretdb) {
		return nil
	}
	log := log.FromContext(ctx)

	desired := ferretdb.Spec.Persistence.Size
	if desired.IsZero() {
		// Fall back to the CRD default for clients that bypass API defaults.
		desired = resource.MustParse("1Gi")
	}

	found := &corev1.PersistentVolumeClaim{}
	err := r.Get(ctx, types.NamespacedName{Name: dataPVCName(ferretdb), Namespace: ferretdb.Namespace}, found)
	switch {
	case err != nil && apierrors.IsNotFound(err):
		pvc := &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{
				Name:      dataPVCName(ferretdb),
				Namespace: ferretdb.Namespace,
			},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
				Resources: corev1.VolumeResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceStorage: desired},
				},
			},
		}
		if ferretdb.Spec.Persistence.StorageClassName != nil {
			pvc.Spec.StorageClassName = ferretdb.Spec.Persistence.StorageClassName
		}
		if err := ctrl.SetControllerReference(ferretdb, pvc, r.Scheme); err != nil {
			return err
		}
		log.Info("Creating a new PersistentVolumeClaim",
			"PersistentVolumeClaim.Namespace", pvc.Namespace, "PersistentVolumeClaim.Name", pvc.Name)
		return r.Create(ctx, pvc)
	case err != nil:
		log.Error(err, "Failed to get PersistentVolumeClaim")
		return err
	case !metav1.IsControlledBy(found, ferretdb):
		// A PVC with the same name exists but was not created by this
		// controller. Never mutate resources we do not own.
		log.Info("Skipping PersistentVolumeClaim update: not controlled by this FerretDB resource",
			"PersistentVolumeClaim.Namespace", found.Namespace, "PersistentVolumeClaim.Name", found.Name)
		return nil
	}

	current := found.Spec.Resources.Requests[corev1.ResourceStorage]
	if desired.Cmp(current) == 0 {
		return nil
	}
	if found.Status.Phase != corev1.ClaimBound {
		// The claim has not bound yet, so its spec is immutable. The desired
		// size is already reflected in the claim spec and will take effect
		// once the claim binds.
		log.Info("PersistentVolumeClaim not bound yet; skipping size update",
			"PersistentVolumeClaim.Namespace", found.Namespace, "PersistentVolumeClaim.Name", found.Name)
		return nil
	}
	if desired.Cmp(current) < 0 {
		return fmt.Errorf("cannot shrink PersistentVolumeClaim %s/%s from %s to %s: volume size can only be grown",
			found.Namespace, found.Name, current.String(), desired.String())
	}

	log.Info("Growing PersistentVolumeClaim",
		"PersistentVolumeClaim.Namespace", found.Namespace, "PersistentVolumeClaim.Name", found.Name,
		"from", current.String(), "to", desired.String())
	found.Spec.Resources.Requests[corev1.ResourceStorage] = desired
	return r.Update(ctx, found)
}

// persistenceEnabled reports whether durable storage is requested for the CR.
func persistenceEnabled(ferretdb *ferretdbv1alpha1.FerretDB) bool {
	return ferretdb.Spec.Persistence.Enabled
}

// dataPVCName returns the name of the PersistentVolumeClaim backing the CR.
func dataPVCName(ferretdb *ferretdbv1alpha1.FerretDB) string {
	return ferretdb.Name + "-data"
}

// SetupWithManager sets up the controller with the Manager.
// Note that the Deployment will be also watched in order to ensure its
// desirable state on the cluster
func (r *FerretDBReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&ferretdbv1alpha1.FerretDB{}).
		Owns(&appsv1.Deployment{}).
		Owns(&corev1.Service{}).
		Owns(&corev1.PersistentVolumeClaim{}).
		Complete(r)
}
