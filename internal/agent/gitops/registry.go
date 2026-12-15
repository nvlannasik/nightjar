package gitops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/nvlannasik/nightjar/internal/contracts/sqsgitops"
	"github.com/nvlannasik/nightjar/pkg/jsstr"
)

// Does an image tag exist (agent/gitops/registry.ts)? A GitOps PR that sets an image nobody pushed
// merges cleanly and fails on the next rollout as ImagePullBackOff. One manifest HEAD through the
// registry's v2 token challenge answers it before the merge: anonymous, so a public image is
// checked and a private one is "not checked", never "fine".

// ImageRef is an image reference split into registry, repository and tag or digest.
type ImageRef struct{ Registry, Repository, Reference string }

const hubHost = "registry-1.docker.io"

// ParseImage splits `nginx`, `o/x:1.2`, `ghcr.io/o/r:tag`, `r@sha256:…`; ok=false is not a reference.
func ParseImage(image string) (ImageRef, bool) {
	s := jsstr.Trim(image)
	if s == "" || strings.ContainsFunc(s, jsstr.IsSpace) {
		return ImageRef{}, false
	}
	nameTag, digest, hasDigest := strings.Cut(s, "@")
	if hasDigest {
		digest, _, _ = strings.Cut(digest, "@") // JS split("@")[1]: what follows the second @ is dropped
	}
	first := ""
	slash := strings.Index(nameTag, "/")
	if slash > 0 {
		first = nameTag[:slash]
	}
	hasRegistry := first != "" && (strings.Contains(first, ".") || strings.Contains(first, ":") || first == "localhost")
	registry, rest := hubHost, nameTag
	if hasRegistry {
		registry, rest = first, nameTag[slash+1:]
	}
	tag := "latest"
	if colon := strings.LastIndex(rest, ":"); colon > strings.LastIndex(rest, "/") {
		tag, rest = rest[colon+1:], rest[:colon]
	}
	if rest == "" {
		return ImageRef{}, false
	}
	if registry == hubHost && !strings.Contains(rest, "/") {
		rest = "library/" + rest
	}
	if registry == "docker.io" {
		registry = hubHost
	}
	ref := ImageRef{registry, rest, tag}
	if hasDigest {
		ref.Reference = digest
	}
	return ref, true
}

// Verdict of an image lookup.
type Verdict int

const (
	ImageUnknown Verdict = iota // not a verdict: the registry did not say
	ImageFound
	ImageMissing
)

// ImageAnswer is what the registry said; Why explains an ImageUnknown.
type ImageAnswer struct {
	Verdict Verdict
	Why     string
}

const accept = "application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.docker.distribution.manifest.v2+json, application/vnd.oci.image.manifest.v1+json"

var challengeParam = regexp.MustCompile(`(\w+)="([^"]*)"`)

// searchEncode is URLSearchParams' form encoding (it keeps `*` and escapes `~`, unlike QueryEscape).
func searchEncode(s string) string {
	return strings.NewReplacer("%2A", "*", "~", "%7E").Replace(url.QueryEscape(s))
}

// ImageExists is one manifest HEAD, following a Bearer challenge once, anonymous, within 8 s:
// 200 exists, 404 does not, anything else is unknown. hc nil = http.DefaultClient.
func ImageExists(ctx context.Context, hc *http.Client, image string) ImageAnswer {
	return imageExists(ctx, hc, image, 8*time.Second)
}

func imageExists(ctx context.Context, hc *http.Client, image string, timeout time.Duration) ImageAnswer {
	ref, ok := ParseImage(image)
	if !ok {
		return ImageAnswer{Why: "not an image reference"}
	}
	if hc == nil {
		hc = http.DefaultClient
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	u := fmt.Sprintf("https://%s/v2/%s/manifests/%s", ref.Registry, ref.Repository, ref.Reference)
	status, hdr, err := head(ctx, hc, u, "")
	if err == nil && status == http.StatusUnauthorized {
		var tok, why string
		if tok, why, err = anonymousToken(ctx, hc, hdr.Get("Www-Authenticate"), ref); err == nil && why != "" {
			return ImageAnswer{Why: why}
		}
		if err == nil {
			status, _, err = head(ctx, hc, u, tok)
		}
	}
	switch {
	case err != nil:
		return ImageAnswer{Why: jsstr.Cut16(netMessage(err), 80)}
	case status == http.StatusOK:
		return ImageAnswer{Verdict: ImageFound}
	case status == http.StatusNotFound:
		return ImageAnswer{Verdict: ImageMissing}
	}
	// Docker Hub answers 401 for a repository that does not exist AND for a private one: not a verdict.
	return ImageAnswer{Why: fmt.Sprintf("the registry answered %d", status)}
}

func netMessage(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "The operation was aborted due to timeout"
	}
	// the cause, not `Head "https://<the whole manifest URL>": …`, which ate the 80 characters
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err.Error()
	}
	return err.Error()
}

func head(ctx context.Context, hc *http.Client, u, bearer string) (int, http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, u, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", accept)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	res, err := hc.Do(req)
	if err != nil {
		return 0, nil, err
	}
	_ = res.Body.Close()
	return res.StatusCode, res.Header, nil
}

// anonymousToken follows a Bearer challenge to a token. A non-empty why is an answer, not an
// error: the registry wants credentials, or gave no anonymous token.
func anonymousToken(ctx context.Context, hc *http.Client, challenge string, ref ImageRef) (tok, why string, err error) {
	p := map[string]string{}
	for _, m := range challengeParam.FindAllStringSubmatch(challenge, -1) {
		p[m[1]] = m[2]
	}
	if !strings.HasPrefix(strings.ToLower(challenge), "bearer") || p["realm"] == "" {
		return "", "the registry wants credentials", nil
	}
	// The realm is the registry's word: never send a request anywhere but https (TS follows any; Go only).
	if ru, err := url.Parse(p["realm"]); err != nil || ru.Scheme != "https" {
		return "", "the token realm is not https", nil
	}
	scope, hasScope := p["scope"]
	if !hasScope {
		scope = "repository:" + ref.Repository + ":pull"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p["realm"]+"?service="+searchEncode(p["service"])+"&scope="+searchEncode(scope), nil)
	if err != nil {
		return "", "", err
	}
	res, err := hc.Do(req)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = res.Body.Close() }()
	var body struct {
		Token       *string `json:"token"`
		AccessToken *string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&body); err != nil {
		return "", "", err
	}
	if body.Token == nil {
		body.Token = body.AccessToken // JS `??`: an empty token is kept, not replaced
	}
	if body.Token == nil || *body.Token == "" {
		return "", "no anonymous token", nil
	}
	return *body.Token, "", nil
}

// RegistryCheck is the "Image exists" check for an image a PR sets.
func RegistryCheck(ctx context.Context, hc *http.Client, image string) sqsgitops.Check {
	return ImageCheck(ImageExists(ctx, hc, image), image)
}
