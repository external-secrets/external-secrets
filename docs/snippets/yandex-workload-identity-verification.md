Save the ExternalSecret manifest above as `external-secret.yaml` and replace the remote resource ID.
Apply it and verify synchronization:

```bash
kubectl apply -f external-secret.yaml
kubectl -n payments wait --for=condition=Ready externalsecret/external-secret --timeout=2m
kubectl -n payments get secret k8s-secret
```
