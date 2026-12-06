# write testdata

`*.expected.json` and `*.requests.json` are what the TypeScript handlers printed and sent
(generated against a mock apiserver). One deliberate deviation: the node PATCH of cordon, uncordon
and drain. TypeScript sent it as `application/json-patch+json` with an object body, which the real
apiserver rejects (400); the Go tools send `application/strategic-merge-patch+json`, as kubectl
does, and the logs here carry that content type on those requests only.

Two more deliberate deviations, both in `k8s_delete_orphan`'s `backupManifest` (the undo of a delete;
the expected files of `orphan_serviceaccount`, `orphan_serviceaccount_no_automount` and
`orphan_configmap_immutable` carry them, everything else is what TypeScript printed):

- It keeps `automountServiceAccountToken` (ServiceAccount) and `immutable` (ConfigMap), whatever their
  value; TypeScript dropped both. A restored ServiceAccount that had `false` would mount API tokens
  into every pod again. They come after the fields TypeScript kept (`data`, `binaryData`, `secrets`,
  `imagePullSecrets`).
- It keeps fields client-node 1.4 does not model in `spec` and `data` (TypeScript's models dropped
  them); unknown `metadata` keys are still dropped, as TypeScript did.

A third, in `k8s_delete_orphan`'s DELETE request (every `orphan_*.requests.json` that has one,
dry runs included): it carries a `DeleteOptions` body with `preconditions: {uid, resourceVersion}`
taken from the safety re-read. TypeScript sent no body, so an object recreated or changed between
the GET and the DELETE was removed unchecked. A 409 from a failed precondition becomes
"... changed since it was checked — re-run the scan"; nothing else in those logs differs.
