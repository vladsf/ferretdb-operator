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
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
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
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"

	ferretdbv1alpha1 "github.com/vladsf/ferretdb-operator/api/v1alpha1"
)

const ferretdbFinalizer = "ferretdb.ferretdb.com/finalizer"

const (
	// ferretdbBinary is the path of the FerretDB binary inside both the v1
	// and v2 operand images.
	ferretdbBinary = "/ferretdb"
	// listenAddrEnvVar configures the MongoDB protocol listen address in
	// both v1 and v2 images.
	listenAddrEnvVar = "FERRETDB_LISTEN_ADDR"
	// postgresURLEnvVar configures the PostgreSQL connection URL in v2
	// images.
	postgresURLEnvVar = "FERRETDB_POSTGRESQL_URL"

	// sqliteImageEnvVar holds the FerretDB v1.x image used by the sqlite
	// backend.
	sqliteImageEnvVar = "FERRETDB_IMAGE"
	// postgreSQLImageEnvVar holds the FerretDB v2.x image used by the
	// postgresql backend.
	postgreSQLImageEnvVar = "FERRETDB_POSTGRESQL_IMAGE"
)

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
	// typeDegradedFerretDB reports storage problems the user must resolve,
	// such as a rejected PVC shrink request or a claim this controller
	// does not own.
	typeDegradedFerretDB = "Degraded"
)

// PVCReconcileError marks PVC problems that only the user can resolve, so
// that Reconcile can surface them as a Degraded status condition and a
// Warning event instead of failing silently in the controller logs.
type PVCReconcileError struct {
	Reason  string
	Message string
}

func (e *PVCReconcileError) Error() string { return e.Message }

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
//+kubebuilder:rbac:groups=core,resources=events,verbs=create;patch
//+kubebuilder:rbac:groups=core,resources=services,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=core,resources=persistentvolumeclaims,verbs=get;list;watch;create;update;patch
//+kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=core,resources=secrets,verbs=get;list;watch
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
		meta.SetStatusCondition(&ferretdb.Status.Conditions, metav1.Condition{Type: typeAvailableFerretDB, Status: metav1.ConditionUnknown, Reason: "Reconciling", Message: "Starting reconciliation", ObservedGeneration: ferretdb.Generation})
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

	// Owned resources (Deployment, Service, PVC) are garbage-collected through
	// owner references, so no cleanup work is needed on deletion. Older
	// versions of the operator added a finalizer; strip it if it is still
	// present so deletion can complete.
	if ferretdb.GetDeletionTimestamp() != nil {
		if controllerutil.ContainsFinalizer(ferretdb, ferretdbFinalizer) {
			log.Info("Removing legacy finalizer from FerretDB")
			controllerutil.RemoveFinalizer(ferretdb, ferretdbFinalizer)
			return ctrl.Result{}, r.Update(ctx, ferretdb)
		}
		return ctrl.Result{}, nil
	}

	// Provision durable storage before the Deployment so the pod can mount it
	// as soon as it is scheduled. Failures that only the user can resolve
	// (shrink request, foreign claim collision) are reported as a Degraded
	// condition and a Warning event; reconciliation keeps retrying until the
	// spec or the claim changes.
	if err := r.reconcilePVC(ctx, ferretdb); err != nil {
		var pvcErr *PVCReconcileError
		if errors.As(err, &pvcErr) {
			meta.SetStatusCondition(&ferretdb.Status.Conditions, metav1.Condition{
				Type:               typeDegradedFerretDB,
				Status:             metav1.ConditionTrue,
				Reason:             pvcErr.Reason,
				Message:            pvcErr.Message,
				ObservedGeneration: ferretdb.Generation,
			})
			if err := r.Status().Update(ctx, ferretdb); err != nil {
				log.Error(err, "Failed to update FerretDB status")
				return ctrl.Result{}, err
			}
			if r.Recorder != nil {
				r.Recorder.Event(ferretdb, "Warning", pvcErr.Reason, pvcErr.Message)
			}
		}
		return ctrl.Result{}, err
	}

	// Storage is healthy again: clear any stale Degraded condition so the
	// status does not keep reporting a resolved problem.
	if meta.RemoveStatusCondition(&ferretdb.Status.Conditions, typeDegradedFerretDB) {
		if err := r.Status().Update(ctx, ferretdb); err != nil {
			log.Error(err, "Failed to update FerretDB status")
			return ctrl.Result{}, err
		}
		// Re-fetch so the object carries the latest resourceVersion for the
		// status updates below.
		if err := r.Get(ctx, req.NamespacedName, ferretdb); err != nil {
			log.Error(err, "Failed to re-fetch ferretdb")
			return ctrl.Result{}, err
		}
	}

	// Check if the deployment already exists, if not create a new one
	found := &appsv1.Deployment{}
	err = r.Get(ctx, types.NamespacedName{Name: ferretdb.Name, Namespace: ferretdb.Namespace}, found)
	if err != nil && apierrors.IsNotFound(err) {
		// Define a new deployment
		dep, err := r.deploymentForFerretDB(ctx, ferretdb)
		if err != nil {
			log.Error(err, "Failed to define new Deployment resource for FerretDB")

			// The following implementation will update the status
			meta.SetStatusCondition(&ferretdb.Status.Conditions, metav1.Condition{Type: typeAvailableFerretDB,
				Status: metav1.ConditionFalse, Reason: "Reconciling",
				Message:            fmt.Sprintf("Failed to create Deployment for the custom resource (%s): (%s)", ferretdb.Name, err),
				ObservedGeneration: ferretdb.Generation})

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
			Message:            fmt.Sprintf("Deployment for custom resource (%s) has %d ready replicas", ferretdb.Name, found.Status.ReadyReplicas),
			ObservedGeneration: ferretdb.Generation}
	} else {
		cond = metav1.Condition{Type: typeAvailableFerretDB,
			Status: metav1.ConditionFalse, Reason: "WaitingForReady",
			Message:            fmt.Sprintf("Waiting for Deployment (%s/%s) to become available", ferretdb.Namespace, ferretdb.Name),
			ObservedGeneration: ferretdb.Generation}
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

	dep, err := r.deploymentForFerretDB(ctx, ferretdb)
	if err != nil {
		log.Error(err, "Failed to define desired Deployment resource for FerretDB")
		return err
	}

	// Compare the full desired spec against the found one so that any drift
	// (ports, volumes, probes, labels, ...) is detected without maintaining a
	// hand-picked field list.
	if equality.Semantic.DeepEqual(found.Spec, dep.Spec) {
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

// deploymentForFerretDB returns a FerretDB Deployment object
func (r *FerretDBReconciler) deploymentForFerretDB(
	ctx context.Context,
	ferretdb *ferretdbv1alpha1.FerretDB) (*appsv1.Deployment, error) {
	ls := labelsForFerretDB(ferretdb.Name)
	podLabels := maps.Clone(ls)

	var image string
	var env []corev1.EnvVar
	var volumes []corev1.Volume
	var volumeMounts []corev1.VolumeMount
	var podAnnotations map[string]string

	// With the sqlite backend, FerretDB v1.x stores its state and SQLite data
	// files either in memory or on the mounted volume. With the postgresql
	// backend, FerretDB v2.x stores data in PostgreSQL with the DocumentDB
	// extension and needs no local volume.
	switch backendType(ferretdb) {
	case ferretdbv1alpha1.BackendPostgreSQL:
		var err error
		if image, err = imageFromEnv(postgreSQLImageEnvVar); err != nil {
			return nil, err
		}
		podLabels["app.kubernetes.io/version"] = imageTagForFerretDB(image)

		switch ref := ferretdb.Spec.Backend.PostgreSQL.SecretRef; {
		case ref != nil:
			env = append(env, corev1.EnvVar{
				Name: postgresURLEnvVar,
				ValueFrom: &corev1.EnvVarSource{
					SecretKeyRef: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{Name: ref.Name},
						Key:                  ref.Key,
					},
				},
			})
			if secret := r.referencedPostURLSecret(ctx, ferretdb); secret != nil {
				// Roll the pod when the Secret changes; env from secretKeyRef
				// does not restart pods by itself.
				podAnnotations = map[string]string{
					postgresURLSecretAnnotation: secret.ResourceVersion,
				}
			}
		default:
			env = append(env, corev1.EnvVar{
				Name:  postgresURLEnvVar,
				Value: ferretdb.Spec.Backend.PostgreSQL.URL,
			})
		}
	default:
		var err error
		if image, err = imageFromEnv(sqliteImageEnvVar); err != nil {
			return nil, err
		}
		podLabels["app.kubernetes.io/version"] = imageTagForFerretDB(image)

		command := []string{ferretdbBinary, "--handler=sqlite", "--state-dir=-", "--sqlite-url=file:./?mode=memory"}
		if persistenceEnabled(ferretdb) {
			command = []string{ferretdbBinary, "--handler=sqlite",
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

		return r.deploymentFor(ferretdb, deploymentParams{
			Labels:       podLabels,
			Image:        image,
			Command:      command,
			Env:          env,
			Volumes:      volumes,
			VolumeMounts: volumeMounts,
		})
	}

	return r.deploymentFor(ferretdb, deploymentParams{
		Labels:       podLabels,
		Annotations:  podAnnotations,
		Image:        image,
		Command:      []string{ferretdbBinary},
		Env:          env,
		Volumes:      volumes,
		VolumeMounts: volumeMounts,
	})
}

// deploymentParams carries the backend-specific pieces of the FerretDB pod.
type deploymentParams struct {
	// Labels are the pod template labels (must include the selector labels).
	Labels map[string]string
	// Annotations are the pod template annotations, e.g. the referenced
	// Secret's resource version.
	Annotations map[string]string
	// Image is the operand image reference.
	Image string
	// Command runs the FerretDB binary with backend-specific flags.
	Command []string
	// Env holds backend-specific environment variables; the listen address
	// is appended by the builder.
	Env          []corev1.EnvVar
	Volumes      []corev1.Volume
	VolumeMounts []corev1.VolumeMount
}

// deploymentFor builds the Deployment from the backend-specific params.
func (r *FerretDBReconciler) deploymentFor(ferretdb *ferretdbv1alpha1.FerretDB, params deploymentParams) (*appsv1.Deployment, error) {
	var replicas int32 = 1
	ls := labelsForFerretDB(ferretdb.Name)

	env := append(params.Env, corev1.EnvVar{
		Name:  listenAddrEnvVar,
		Value: fmt.Sprintf(":%d", ferretdb.Spec.ContainerPort),
	})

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
					Labels:      params.Labels,
					Annotations: params.Annotations,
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
						Image:           params.Image,
						Name:            "ferretdb",
						ImagePullPolicy: corev1.PullIfNotPresent,
						VolumeMounts:    params.VolumeMounts,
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
						// Probe the listen port so "Available" reflects FerretDB
						// actually accepting connections, not just the container
						// process running.
						ReadinessProbe: &corev1.Probe{
							ProbeHandler: corev1.ProbeHandler{
								TCPSocket: &corev1.TCPSocketAction{
									Port: intstr.FromInt32(ferretdb.Spec.ContainerPort),
								},
							},
							InitialDelaySeconds: 5,
							PeriodSeconds:       10,
						},
						LivenessProbe: &corev1.Probe{
							ProbeHandler: corev1.ProbeHandler{
								TCPSocket: &corev1.TCPSocketAction{
									Port: intstr.FromInt32(ferretdb.Spec.ContainerPort),
								},
							},
							InitialDelaySeconds: 15,
							PeriodSeconds:       20,
						},
						Env:     env,
						Command: params.Command,
					}},
					Volumes: params.Volumes,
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

// imageFromEnv gets an operand image from the given environment variable
// defined in the config/manager/manager.yaml.
func imageFromEnv(envVar string) (string, error) {
	image, found := os.LookupEnv(envVar)
	if !found || image == "" {
		return "", fmt.Errorf("unable to find %s environment variable with the image", envVar)
	}
	return image, nil
}

// imageTagForFerretDB returns the tag portion of an operand image, falling
// back to the full image reference (and then "unknown") when no tag is
// present.
func imageTagForFerretDB(image string) string {
	if image == "" {
		return "unknown"
	}
	if idx := strings.LastIndex(image, ":"); idx != -1 && !strings.Contains(image[idx:], "/") {
		return image[idx+1:]
	}
	return image
}

// referencedPostURLSecret returns the Secret holding the PostgreSQL
// connection URL for the CR, or nil when the CR uses an inline URL or the
// Secret cannot be read. Errors are logged and ignored: the Deployment will
// surface the missing credential via the secretKeyRef.
func (r *FerretDBReconciler) referencedPostURLSecret(
	ctx context.Context,
	ferretdb *ferretdbv1alpha1.FerretDB,
) *corev1.Secret {
	pg := ferretdb.Spec.Backend.PostgreSQL
	if pg == nil || pg.SecretRef == nil {
		return nil
	}
	secret := &corev1.Secret{}
	if err := r.Get(ctx, types.NamespacedName{Name: pg.SecretRef.Name, Namespace: ferretdb.Namespace}, secret); err != nil {
		return nil
	}
	return secret
}

// reconcilePVC creates the PersistentVolumeClaim backing FerretDB when
// persistence is enabled. The claim is owned by the CR so it is
// garbage-collected with it. On drift, the claim is only grown: shrinking a
// PVC is rejected because Kubernetes does not support it.
func (r *FerretDBReconciler) reconcilePVC(
	ctx context.Context,
	ferretdb *ferretdbv1alpha1.FerretDB,
) error {
	if !persistenceEnabled(ferretdb) || backendType(ferretdb) != ferretdbv1alpha1.BackendSQLite {
		// Persistence only applies to the sqlite backend; CEL validation
		// rejects persistence on the postgresql backend, but stay safe here.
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
		// controller. Never mount or mutate resources we do not own: the
		// Deployment would otherwise write FerretDB data into it.
		log.Info("Refusing to use PersistentVolumeClaim not controlled by this FerretDB resource",
			"PersistentVolumeClaim.Namespace", found.Namespace, "PersistentVolumeClaim.Name", found.Name)
		return &PVCReconcileError{
			Reason: "ForeignPVC",
			Message: fmt.Sprintf("PersistentVolumeClaim %s/%s exists but is not controlled by this resource; "+
				"delete or rename it so the operator can provision its own claim (%s)",
				found.Namespace, found.Name, dataPVCName(ferretdb)),
		}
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
		return &PVCReconcileError{
			Reason: "ShrinkRejected",
			Message: fmt.Sprintf("cannot shrink PersistentVolumeClaim %s/%s from %s to %s: volume size can only be grown",
				found.Namespace, found.Name, current.String(), desired.String()),
		}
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

// backendType reports the effective backend for the CR. An unset type
// (including resources created before the field existed) means sqlite.
func backendType(ferretdb *ferretdbv1alpha1.FerretDB) ferretdbv1alpha1.BackendType {
	if ferretdb.Spec.Backend.Type == ferretdbv1alpha1.BackendPostgreSQL {
		return ferretdbv1alpha1.BackendPostgreSQL
	}
	return ferretdbv1alpha1.BackendSQLite
}

// postgresURLSecretIndex is the field index used to find FerretDB resources
// referencing a Secret for their PostgreSQL connection URL.
const postgresURLSecretIndex = "spec.backend.postgresql.secretRef.name"

// postgresURLSecretAnnotation is set on the pod template to the resource
// version of the referenced Secret, so URL rotations roll the pod.
const postgresURLSecretAnnotation = "ferretdb.ferretdb.com/postgresql-url-secret-resource-version"

// mapSecretToFerretDBs enqueues reconcile requests for every FerretDB CR
// whose PostgreSQL connection URL comes from the given Secret.
func (r *FerretDBReconciler) mapSecretToFerretDBs(
	ctx context.Context,
	obj client.Object,
) []ctrl.Request {
	log := log.FromContext(ctx)

	secret, ok := obj.(*corev1.Secret)
	if !ok {
		return nil
	}
	list := &ferretdbv1alpha1.FerretDBList{}
	if err := r.List(ctx, list,
		client.InNamespace(secret.Namespace),
		client.MatchingFields{postgresURLSecretIndex: secret.Name},
	); err != nil {
		log.Error(err, "Failed to list FerretDB resources referencing Secret",
			"Secret.Namespace", secret.Namespace, "Secret.Name", secret.Name)
		return nil
	}
	requests := make([]ctrl.Request, 0, len(list.Items))
	for i := range list.Items {
		requests = append(requests, ctrl.Request{NamespacedName: types.NamespacedName{
			Name:      list.Items[i].Name,
			Namespace: list.Items[i].Namespace,
		}})
	}
	return requests
}

// SetupWithManager sets up the controller with the Manager.
// Note that the Deployment will be also watched in order to ensure its
// desirable state on the cluster
func (r *FerretDBReconciler) SetupWithManager(mgr ctrl.Manager) error {
	// Index FerretDB CRs by the Secret holding their PostgreSQL connection
	// URL so Secret changes can be mapped back to reconcile requests.
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &ferretdbv1alpha1.FerretDB{},
		postgresURLSecretIndex, func(o client.Object) []string {
			fr := o.(*ferretdbv1alpha1.FerretDB)
			if fr.Spec.Backend.PostgreSQL == nil || fr.Spec.Backend.PostgreSQL.SecretRef == nil {
				return nil
			}
			return []string{fr.Spec.Backend.PostgreSQL.SecretRef.Name}
		}); err != nil {
		return err
	}

	return ctrl.NewControllerManagedBy(mgr).
		For(&ferretdbv1alpha1.FerretDB{}).
		Owns(&appsv1.Deployment{}).
		Owns(&corev1.Service{}).
		Owns(&corev1.PersistentVolumeClaim{}).
		Watches(&corev1.Secret{}, handler.EnqueueRequestsFromMapFunc(r.mapSecretToFerretDBs)).
		Complete(r)
}
