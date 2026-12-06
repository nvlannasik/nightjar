# write testdata

`*.expected.json` and `*.requests.json` are what the TypeScript handlers printed and sent
(generated against a mock apiserver). One deliberate deviation: the node PATCH of cordon, uncordon
and drain. TypeScript sent it as `application/json-patch+json` with an object body, which the real
apiserver rejects (400); the Go tools send `application/strategic-merge-patch+json`, as kubectl
does, and the logs here carry that content type on those requests only.
