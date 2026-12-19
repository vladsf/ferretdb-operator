# ferretdb-operator
Simple FerretDB Kubernetes Operator

## Description
The Kubernetes Operator creates FerretDB-specific resources in Kubernetes as custom resources.

## Getting Started
You’ll need a Kubernetes cluster to run against. You can use [KIND](https://sigs.k8s.io/kind) to get a local cluster for testing, or run against a remote cluster.
**Note:** Your controller will automatically use the current context in your kubeconfig file (i.e. whatever cluster `kubectl cluster-info` shows).

### Running on the cluster
1. Install Instances of Custom Resources:

```sh
kubectl apply -f config/samples/
```

2. Build and push your image to the location specified by `IMG`:

```sh
make docker-build docker-push IMG=<some-registry>/ferretdb-operator:tag
```

3. Deploy the controller to the cluster with the image specified by `IMG`:

```sh
make deploy IMG=<some-registry>/ferretdb-operator:tag
```

### Uninstall CRDs
To delete the CRDs from the cluster:

```sh
make uninstall
```

### Undeploy controller
UnDeploy the controller from the cluster:

```sh
make undeploy
```

## Contributing
// TODO(user): Add detailed information on how you would like others to contribute to this project

### How it works
This project aims to follow the Kubernetes [Operator pattern](https://kubernetes.io/docs/concepts/extend-kubernetes/operator/).

It uses [Controllers](https://kubernetes.io/docs/concepts/architecture/controller/),
which provide a reconcile function responsible for synchronizing resources until the desired state is reached on the cluster.

### Test It Out
1. Install the CRDs into the cluster:

```sh
make install
```

2. Run your controller (this will run in the foreground, so switch to a new terminal if you want to leave it running):

```sh
make run
```

**NOTE:** You can also run this in one step by running: `make install run`

### Modifying the API definitions
If you are editing the API definitions, generate the manifests such as CRs or CRDs using:

```sh
make manifests
```

### Backends

The operator supports two FerretDB image lines, selected by `spec.backend.type`:

| Backend | FerretDB version | Image (env var) | Storage |
|---|---|---|---|
| `sqlite` (default) | v1.x | `FERRETDB_IMAGE` | In memory, or a PVC when persistence is enabled |
| `postgresql` | v2.x | `FERRETDB_POSTGRESQL_IMAGE` | PostgreSQL with the [DocumentDB extension](https://docs.ferretdb.io/installation/documentdb/) (not managed by this operator) |

### sqlite (default)

Resources without a `spec.backend` field keep the historic behavior: FerretDB
v1.x with the embedded SQLite handler, either in memory or on a PVC.

### postgresql

FerretDB v2.x requires a PostgreSQL server with the DocumentDB extension. The
operator does not manage that server; point the resource at an existing one:

```yaml
apiVersion: ferretdb.ferretdb.com/v1alpha1
kind: FerretDB
metadata:
  name: ferretdb-postgresql
spec:
  backend:
    type: postgresql
    postgresql:
      url: postgres://user:password@postgres:5432/ferretdb
      # or reference a Secret key instead of an inline URL:
      # secretRef:
      #   name: ferretdb-postgresql
      #   key: url
```

When the URL comes from a Secret, the operator watches it and rolls the pod on
change. Persistence settings do not apply to this backend.

### Persistence

By default (with the `sqlite` backend), FerretDB runs with in-memory storage:
**all data is lost when the pod restarts**.
To store data durably, enable persistence. The operator then creates a
`PersistentVolumeClaim` (named `<resource-name>-data`) and mounts it at `/data`:

```yaml
apiVersion: ferretdb.ferretdb.com/v1alpha1
kind: FerretDB
metadata:
  name: ferretdb-persistent
spec:
  containerPort: 27017
  backend:
    type: sqlite
  persistence:
    enabled: true
    size: 2Gi                # optional, default 1Gi; can only be grown, never shrunk
    # storageClassName: standard  # optional; defaults to the cluster StorageClass
```

The claim can be resized by increasing `size`; shrinking is rejected. Disabling
persistence again switches the workload back to in-memory storage, and the PVC is
left in place (and deleted only when the FerretDB resource itself is deleted).
If a PVC named `<resource-name>-data` already exists but was not created by the
operator, reconciliation reports `Degraded` and refuses to start the workload
rather than mounting a claim it does not own.

See `config/samples/` for complete examples.

**NOTE:** Run `make --help` for more information on all potential `make` targets

More information can be found via the [Kubebuilder Documentation](https://book.kubebuilder.io/introduction.html)

## License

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

