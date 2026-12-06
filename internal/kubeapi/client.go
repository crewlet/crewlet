package kubeapi

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// The in-cluster files and variables every pod is given (Kubernetes,
// "Accessing the API from within a Pod").
const (
	ServiceAccountDir = "/var/run/secrets/kubernetes.io/serviceaccount"
	hostVar           = "KUBERNETES_SERVICE_HOST"
	portVar           = "KUBERNETES_SERVICE_PORT"
)

// callBudget bounds one call that is not a watch: the API server answers a
// create, get, list or delete of one namespace's objects in well under a
// second, so half a minute is an API server that is not answering.
const callBudget = 30 * time.Second

// answerBytes bounds an answer read into memory: a page of pods at the page
// size below, each a few kilobytes, with room to spare.
const answerBytes = 8 << 20

// pageSize is how many objects one list call asks for. A boxes namespace holds
// what its quota admits, a few dozen pods; a page this size reads it in one.
const pageSize = 500

// Options configure a [Client].
type Options struct {
	// Server is the API server's base URL, https.
	Server string
	// TokenFile is read before every call for the bearer token.
	TokenFile string
	// CAFile holds the PEM certificates the API server's is verified by.
	CAFile string
	// Transport, when set, replaces the TLS transport built from CAFile: a
	// test's server.
	Transport http.RoundTripper
}

// InCluster is the options of a client in the pod it runs in: the API server
// the kubelet names and the projected token and authority.
func InCluster() (Options, error) {
	host, port := os.Getenv(hostVar), os.Getenv(portVar)
	if host == "" || port == "" {
		return Options{}, fmt.Errorf("kubeapi: %s and %s are not set, so this process is not in a pod "+
			"of a cluster: the kubernetes cell runs only on an engine that runs in one", hostVar, portVar)
	}
	return Options{
		Server:    "https://" + net.JoinHostPort(host, port),
		TokenFile: ServiceAccountDir + "/token",
		CAFile:    ServiceAccountDir + "/ca.crt",
	}, nil
}

// Client calls one API server.
type Client struct {
	server    *url.URL
	tokenFile string
	http      *http.Client
}

// New validates the options and reads the authority.
func New(opts Options) (*Client, error) {
	server, err := url.Parse(opts.Server)
	if err != nil || server.Scheme != "https" || server.Host == "" {
		return nil, fmt.Errorf("kubeapi: the API server %q is not an https URL", opts.Server)
	}
	if opts.TokenFile == "" {
		return nil, errors.New("kubeapi: no token file names the engine to the API server")
	}
	transport := opts.Transport
	if transport == nil {
		pem, err := os.ReadFile(opts.CAFile)
		if err != nil {
			return nil, fmt.Errorf("kubeapi: read the cluster's authority: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("kubeapi: %s holds no PEM certificate", opts.CAFile)
		}
		// No proxy: the API server is inside the cluster, and a proxy the
		// environment names would carry the token.
		transport = &http.Transport{
			TLSClientConfig:     &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
			ForceAttemptHTTP2:   true,
			MaxIdleConnsPerHost: 4,
			IdleConnTimeout:     90 * time.Second,
		}
	}
	return &Client{server: server, tokenFile: opts.TokenFile, http: &http.Client{
		Transport: transport,
		// A REDIRECT IS A REFUSAL: the API server never answers one, and
		// following one would send the token elsewhere.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

// Status is the API server's refusal envelope.
type Status struct {
	Code    int    `json:"code"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

func (s *Status) Error() string {
	return fmt.Sprintf("kubeapi: the API server answered %d %s: %s", s.Code, s.Reason, s.Message)
}

// The reasons the cell acts on.
const (
	ReasonNotFound      = "NotFound"
	ReasonAlreadyExists = "AlreadyExists"
	ReasonConflict      = "Conflict"
	ReasonForbidden     = "Forbidden"
	// ReasonExpired and ReasonGone end a watch whose resourceVersion is
	// older than the API server keeps.
	ReasonExpired = "Expired"
	ReasonGone    = "Gone"
)

// IsReason reports whether err is the API server's refusal with reason.
func IsReason(err error, reason string) bool {
	var s *Status
	return errors.As(err, &s) && s.Reason == reason
}

// IsNotFound reports whether err says the object does not exist.
func IsNotFound(err error) bool { return IsReason(err, ReasonNotFound) }

// QuotaExceeded reports whether err is a create a namespace's ResourceQuota
// refused: 403 Forbidden whose message says the quota is exceeded, the API
// server's quota admission's own words.
func QuotaExceeded(err error) bool {
	var s *Status
	return errors.As(err, &s) && s.Code == http.StatusForbidden && strings.Contains(s.Message, "exceeded quota")
}

func podsPath(ns string) string { return "/api/v1/namespaces/" + url.PathEscape(ns) + "/pods" }
func secretsPath(ns string) string {
	return "/api/v1/namespaces/" + url.PathEscape(ns) + "/secrets"
}

// CreatePod creates p in ns.
func (c *Client) CreatePod(ctx context.Context, ns string, p *Pod) (*Pod, error) {
	p.APIVersion, p.Kind = "v1", "Pod"
	var out Pod
	return &out, c.call(ctx, http.MethodPost, podsPath(ns), nil, p, &out)
}

// DryRunPod asks for p created in ns as a dry run (dryRun=All): admission,
// the namespace's quota among it, answers as it would the create, and nothing
// is stored.
func (c *Client) DryRunPod(ctx context.Context, ns string, p *Pod) error {
	p.APIVersion, p.Kind = "v1", "Pod"
	return c.call(ctx, http.MethodPost, podsPath(ns), url.Values{"dryRun": {"All"}}, p, nil)
}

// GetPod reads one pod.
func (c *Client) GetPod(ctx context.Context, ns, name string) (*Pod, error) {
	var out Pod
	return &out, c.call(ctx, http.MethodGet, podsPath(ns)+"/"+url.PathEscape(name), nil, nil, &out)
}

// GetPodAt is GetPod with the API server's time as it answered. An answer
// with no Date is refused, since the caller asked for the server's clock
// rather than this node's.
func (c *Client) GetPodAt(ctx context.Context, ns, name string) (*Pod, time.Time, error) {
	var out Pod
	at, err := c.callAt(ctx, http.MethodGet, podsPath(ns)+"/"+url.PathEscape(name), nil, nil, &out)
	if err == nil && at.IsZero() {
		err = errNoServerTime
	}
	return &out, at, err
}

// ListPods lists the pods in ns that selector, a label selector, matches.
func (c *Client) ListPods(ctx context.Context, ns, selector string) ([]Pod, error) {
	pods, _, err := listAll[Pod](ctx, c, podsPath(ns), selector)
	return pods, err
}

// ListPodsAt is ListPods with the API server's time as it answered the first
// page, which no pod of the list was read before. An answer with no Date is
// refused, as GetPodAt refuses one.
func (c *Client) ListPodsAt(ctx context.Context, ns, selector string) ([]Pod, time.Time, error) {
	pods, at, err := listAll[Pod](ctx, c, podsPath(ns), selector)
	if err == nil && at.IsZero() {
		return nil, time.Time{}, errNoServerTime
	}
	return pods, at, err
}

// errNoServerTime is an answer that carried no Date header.
var errNoServerTime = errors.New("kubeapi: the API server's answer carries no Date, so its time is unknown")

// ListPodMetrics lists the resource metrics of every pod in ns that the
// cluster's resource metrics API holds. A cluster that serves no such API
// answers it not found, and an account not allowed to read it forbidden.
func (c *Client) ListPodMetrics(ctx context.Context, ns string) ([]PodMetrics, error) {
	metrics, _, err := listAll[PodMetrics](ctx, c,
		"/apis/metrics.k8s.io/v1beta1/namespaces/"+url.PathEscape(ns)+"/pods", "")
	return metrics, err
}

// DeletePod deletes a pod, at uid where one is given so a pod made again
// under the name is never deleted in its place. One already gone is no error.
func (c *Client) DeletePod(ctx context.Context, ns, name, uid string) error {
	return c.delete(ctx, podsPath(ns)+"/"+url.PathEscape(name), uid)
}

// WatchPod watches one pod from resourceVersion until done reports true of
// it, ctx ends or the API server ends the watch, and answers the pod as done
// last saw it. A watch the API server ended is answered with the last pod
// seen and no error: the caller reads the pod again and watches on.
func (c *Client) WatchPod(ctx context.Context, ns, name, resourceVersion string, done func(*Pod) bool) (*Pod, error) {
	q := url.Values{
		"watch":           {"1"},
		"fieldSelector":   {"metadata.name=" + name},
		"resourceVersion": {resourceVersion},
		// The API server ends a watch at this many seconds itself, so a
		// connection a proxy dropped silently is never waited on for long.
		"timeoutSeconds": {"60"},
	}
	resp, err := c.send(ctx, http.MethodGet, podsPath(ns), q, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	var last *Pod
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64<<10), answerBytes)
	for scanner.Scan() {
		var ev watchEvent[json.RawMessage]
		if err := json.Unmarshal(scanner.Bytes(), &ev); err != nil {
			return last, fmt.Errorf("kubeapi: a watch event did not decode: %w", err)
		}
		switch ev.Type {
		case "ERROR":
			var s Status
			if json.Unmarshal(ev.Object, &s) == nil && s.Code != 0 {
				return last, &s
			}
			return last, errors.New("kubeapi: the watch answered an error event")
		case "DELETED":
			return last, &Status{Code: http.StatusNotFound, Reason: ReasonNotFound, Message: "the pod was deleted"}
		case "ADDED", "MODIFIED":
			var p Pod
			if err := json.Unmarshal(ev.Object, &p); err != nil {
				return last, fmt.Errorf("kubeapi: a watched pod did not decode: %w", err)
			}
			last = &p
			if done(last) {
				return last, nil
			}
		}
	}
	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		return last, fmt.Errorf("kubeapi: the watch was cut off: %w", err)
	}
	return last, ctx.Err()
}

// CreateSecret creates s in ns.
func (c *Client) CreateSecret(ctx context.Context, ns string, s *Secret) (*Secret, error) {
	s.APIVersion, s.Kind = "v1", "Secret"
	var out Secret
	return &out, c.call(ctx, http.MethodPost, secretsPath(ns), nil, s, &out)
}

// GetSecret reads one Secret.
func (c *Client) GetSecret(ctx context.Context, ns, name string) (*Secret, error) {
	var out Secret
	return &out, c.call(ctx, http.MethodGet, secretsPath(ns)+"/"+url.PathEscape(name), nil, nil, &out)
}

// GetConfigMap reads one ConfigMap.
func (c *Client) GetConfigMap(ctx context.Context, ns, name string) (*ConfigMap, error) {
	var out ConfigMap
	return &out, c.call(ctx, http.MethodGet,
		"/api/v1/namespaces/"+url.PathEscape(ns)+"/configmaps/"+url.PathEscape(name), nil, nil, &out)
}

func listAll[T any](ctx context.Context, c *Client, path, selector string) ([]T, time.Time, error) {
	var (
		out   []T
		first time.Time
	)
	cont := ""
	for {
		q := url.Values{"limit": {fmt.Sprint(pageSize)}}
		if selector != "" {
			q.Set("labelSelector", selector)
		}
		if cont != "" {
			q.Set("continue", cont)
		}
		var page list[T]
		at, err := c.callAt(ctx, http.MethodGet, path, q, nil, &page)
		if err != nil {
			return nil, time.Time{}, err
		}
		if first.IsZero() {
			first = at
		}
		out = append(out, page.Items...)
		if cont = page.Metadata.Continue; cont == "" {
			return out, first, nil
		}
	}
}

func (c *Client) delete(ctx context.Context, path, uid string) error {
	body := map[string]any{"propagationPolicy": "Background"}
	if uid != "" {
		body["preconditions"] = map[string]string{"uid": uid}
	}
	err := c.call(ctx, http.MethodDelete, path, nil, body, nil)
	if IsNotFound(err) {
		return nil
	}
	return err
}

// call sends one request bounded by [callBudget] and decodes its answer.
func (c *Client) call(ctx context.Context, method, path string, q url.Values, body, out any) error {
	_, err := c.callAt(ctx, method, path, q, body, out)
	return err
}

// callAt is call, answering the API server's time from the answer's Date
// header (whole seconds, as HTTP dates are), or the zero time where it sent
// none.
func (c *Client) callAt(ctx context.Context, method, path string, q url.Values, body, out any) (time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, callBudget)
	defer cancel()
	resp, err := c.send(ctx, method, path, q, body)
	if err != nil {
		return time.Time{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	at, _ := http.ParseTime(resp.Header.Get("Date"))
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, answerBytes))
		return at, nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, answerBytes)).Decode(out); err != nil {
		return time.Time{}, fmt.Errorf("kubeapi: the answer to %s %s did not decode: %w", method, path, err)
	}
	return at, nil
}

// send sends one request with the token read now, answering a refusal as its
// [*Status]; the caller closes a success's body.
func (c *Client) send(ctx context.Context, method, path string, q url.Values, body any) (*http.Response, error) {
	token, err := os.ReadFile(c.tokenFile)
	if err != nil {
		return nil, fmt.Errorf("kubeapi: read the pod's token: %w", err)
	}
	var reader io.Reader
	if body != nil {
		raw, merr := json.Marshal(body)
		if merr != nil {
			return nil, merr
		}
		reader = bytes.NewReader(raw)
	}
	u := *c.server
	u.Path = strings.TrimSuffix(c.server.Path, "/") + path
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, method, u.String(), reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("kubeapi: %s %s: %w", method, path, err)
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil
	}
	defer func() { _ = resp.Body.Close() }()
	var s Status
	if err := json.NewDecoder(io.LimitReader(resp.Body, answerBytes)).Decode(&s); err != nil || s.Code == 0 {
		s = Status{Code: resp.StatusCode, Reason: http.StatusText(resp.StatusCode)}
	}
	return nil, &s
}
