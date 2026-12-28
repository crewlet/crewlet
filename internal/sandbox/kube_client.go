package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
	utilexec "k8s.io/client-go/util/exec"
	"k8s.io/klog/v2"
	metricsclient "k8s.io/metrics/pkg/client/clientset/versioned"
	"k8s.io/streaming/pkg/httpstream"
)

// KubeAPI is the Kubernetes API of the cluster the engine runs in, as the
// kubernetes cell reaches it: client-go's clients of the core and resource
// metrics APIs, and the exec of a command in a box's pod. A suite stands a
// fake cluster in (internal/sandbox/kubetest).
type KubeAPI struct {
	Core    kubernetes.Interface
	Metrics metricsclient.Interface
	Exec    KubeExec
	// Clock is the API server's time, for a fake cluster whose answers carry
	// no Date; nil reads it off each timed read's answer ([kubeDating]).
	Clock func() time.Time
}

// KubeExec runs argv in the box container of the pod named pod in namespace,
// its standard streams wired to stdin (never nil: a command rides it), stdout
// and stderr, and answers the status it exited with. An error is a command that
// did not run to its exit: the API server did not open its exec in time, it or
// the kubelet refused or dropped the stream, or ctx ended.
type KubeExec func(ctx context.Context, namespace, pod string, argv []string, stdin io.Reader,
	stdout, stderr io.Writer) (int, error)

// kubeCallBudget bounds one call to the API server that is not a watch or an
// exec stream, and the opening of one that is an exec ([streamOpened]): client-go's
// rest.Config.Timeout would end those too, so each such call takes its own
// deadline instead.
const kubeCallBudget = 30 * time.Second

// NewKubeAPI is the API of the cluster the engine's pod runs in, through the
// token its kubelet projects, which client-go reads again as the kubelet
// rotates it.
func NewKubeAPI() (*KubeAPI, error) {
	in, err := rest.InClusterConfig()
	if err != nil {
		return nil, fmt.Errorf("the engine reaches the Kubernetes API from the pod it runs in, and found "+
			"no in-cluster configuration (KUBERNETES_SERVICE_HOST and the pod's service account token): %w", err)
	}
	return newKubeAPI(in)
}

// newKubeAPI is the API reached as in says, with the engine's own settings
// ([kubeConfig]).
func newKubeAPI(in *rest.Config) (*KubeAPI, error) {
	cfg := kubeConfig(in)
	client, err := rest.HTTPClientFor(cfg)
	if err != nil {
		return nil, fmt.Errorf("sandbox: the Kubernetes API's client: %w", err)
	}
	// NO REDIRECT IS FOLLOWED: client-go adds the token to every request its
	// transport sends, a redirected one to another host included.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	core, err := kubernetes.NewForConfigAndClient(cfg, client)
	if err != nil {
		return nil, fmt.Errorf("sandbox: the Kubernetes API's client: %w", err)
	}
	metrics, err := metricsclient.NewForConfigAndClient(cfg, client)
	if err != nil {
		return nil, fmt.Errorf("sandbox: the resource metrics API's client: %w", err)
	}
	return &KubeAPI{Core: core, Metrics: metrics, Exec: kubeStreamExec(cfg, core, kubeCallBudget)}, nil
}

// kubeConfig is in with the engine's settings: no proxy, whatever the
// environment says, as the engine dials its own cluster; no client-side rate
// limit (QPS -1); each answer's Date recorded for a timed read ([kubeDating]);
// the API server's warnings in the engine's log.
//
// NO CLIENT-SIDE LIMIT because client-go's default of 5 a second, bursting to
// 10, throttles a node at about 70 running boxes (two reads and three execs
// each per poll), and the API server's own priority and fairness already
// bounds every client by its service account.
func kubeConfig(in *rest.Config) *rest.Config {
	cfg := rest.CopyConfig(in)
	cfg.QPS = -1
	cfg.Proxy = func(*http.Request) (*url.URL, error) { return nil, nil }
	cfg.UserAgent = "crewlet"
	cfg.WarningHandlerWithContext = kubeWarnings{}
	cfg.Wrap(func(rt http.RoundTripper) http.RoundTripper { return kubeDating{next: rt} })
	return cfg
}

// CLIENT-GO'S OWN LOG GOES TO THE ENGINE'S as the package loads, never as a
// client is made: klog keeps one logger for the process and sets it with no lock,
// so none may be set once a goroutine of client-go's could read it.
func init() { klog.SetSlogLogger(log) }

// kubeStreamLog is client-go's account of an exec's stream, its errors told at debug. WHAT
// BECAME OF A STREAM IS THE EXEC'S ERROR, and only its caller knows whether that is one: a run
// that was stopped and every closed box end theirs themselves, which client-go tells at ERROR.
type kubeStreamLog struct{ klog.LogSink }

// kubeStreamDebug is [slog.LevelDebug] as klog counts, the other way round.
const kubeStreamDebug = int(-slog.LevelDebug)

func (l kubeStreamLog) Error(err error, msg string, keysAndValues ...any) {
	if l.Enabled(kubeStreamDebug) {
		l.Info(kubeStreamDebug, msg, append(slices.Clip(keysAndValues), "error", err)...)
	}
}

func (l kubeStreamLog) WithValues(keysAndValues ...any) klog.LogSink {
	return kubeStreamLog{l.LogSink.WithValues(keysAndValues...)}
}

func (l kubeStreamLog) WithName(name string) klog.LogSink {
	return kubeStreamLog{l.LogSink.WithName(name)}
}

// kubeWarnings logs the API server's warnings, a deprecation among them.
type kubeWarnings struct{}

func (kubeWarnings) HandleWarningHeaderWithContext(ctx context.Context, code int, _ string, text string) {
	log.WarnContext(ctx, "kubernetes_api_warning", "code", code, "warning", text)
}

// kubeDateKey keys the sink a timed read's answers' Date goes to.
type kubeDateKey struct{}

// kubeDateSink holds the Date of the last answer a call made under it got.
type kubeDateSink struct {
	mu sync.Mutex
	at time.Time
}

// kubeDating records each answer's Date in the sink on its request's context.
type kubeDating struct{ next http.RoundTripper }

func (d kubeDating) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := d.next.RoundTrip(req)
	if sink, ok := req.Context().Value(kubeDateKey{}).(*kubeDateSink); ok && err == nil {
		if at, parsed := http.ParseTime(resp.Header.Get("Date")); parsed == nil {
			sink.mu.Lock()
			sink.at = at.UTC()
			sink.mu.Unlock()
		}
	}
	return resp, err
}

// errNoServerTime is a timed read whose answer carried no Date.
var errNoServerTime = errors.New("sandbox: the Kubernetes API's answer carries no Date, so its time is unknown")

// dated runs read, one call bounded by [kubeCallBudget], and answers the API
// server's time as it answered (to the second its Date carries). An answer
// with no Date is refused: the caller asked for the server's clock, not this
// node's.
func (a *KubeAPI) dated(ctx context.Context, read func(ctx context.Context) error) (time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, kubeCallBudget)
	defer cancel()
	if a.Clock != nil {
		err := read(ctx)
		return a.Clock(), err
	}
	sink := &kubeDateSink{}
	if err := read(context.WithValue(ctx, kubeDateKey{}, sink)); err != nil {
		return time.Time{}, err
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if sink.at.IsZero() {
		return time.Time{}, errNoServerTime
	}
	return sink.at, nil
}

// kubeStreamExec execs over the API server's pods/exec by WebSocket, which one of
// Kubernetes 1.30 or later upgrades to, waiting at most opening for it to open the exec
// ([streamOpened]). NO SPDY BEHIND IT, as kubectl has: nothing ends one whose API server went
// silent. The command and its words never ride the URL past argv, which is one of the
// cell's two constant frames ([framed]); its script rides stdin.
func kubeStreamExec(cfg *rest.Config, core kubernetes.Interface, opening time.Duration) KubeExec {
	return func(ctx context.Context, namespace, pod string, argv []string, stdin io.Reader,
		stdout, stderr io.Writer) (int, error) {
		target := core.CoreV1().RESTClient().Post().Resource("pods").Namespace(namespace).Name(pod).
			SubResource("exec").VersionedParams(&corev1.PodExecOptions{
			Container: kubeContainer, Command: argv, Stdin: true, Stdout: true, Stderr: true,
		}, scheme.ParameterCodec).URL()
		exec, err := remotecommand.NewWebSocketExecutor(cfg, http.MethodGet, target.String())
		if err != nil {
			return 0, err
		}
		own := klog.Background()
		ctx = klog.NewContext(ctx, own.WithSink(kubeStreamLog{own.GetSink()}))
		err = streamOpened(ctx, opening, stdin, stdout, stderr,
			func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer) error {
				return exec.StreamWithContext(ctx, remotecommand.StreamOptions{Stdin: stdin, Stdout: stdout, Stderr: stderr})
			})
		var exited utilexec.CodeExitError
		switch {
		case err == nil:
			return 0, nil
		case errors.As(err, &exited) && exited.Code >= 0 && exited.Code <= 255:
			return exited.Code, nil
		}
		return 0, notUpgraded(err)
	}
}

// notUpgraded is err, an exec's, naming what to look at where the exec was refused its
// WebSocket. One answered with a Kubernetes status says itself what is wrong (a pod that is
// gone), but for a right the engine lacks: it names the one verb it asked for first, where a
// WebSocket exec is a GET, authorised as `get` on every version and as `create` too from
// 1.35. An API server older than 1.30 answers a bare 403.
func notUpgraded(err error) error {
	var refused *httpstream.UpgradeFailureError
	var status apierrors.APIStatus
	switch {
	case !errors.As(err, &refused):
		return err
	case apierrors.IsForbidden(refused.Cause):
		return fmt.Errorf("the exec was refused, so its command did not run: the engine's account needs both get and "+
			"create on pods/exec in the boxes' namespace: %w", err)
	case errors.As(refused.Cause, &status):
		return err
	}
	return fmt.Errorf("the exec was refused its WebSocket, so its command did not run: look at the API server's "+
		"version, which has to be Kubernetes 1.30 or later, and at any proxy or gateway in front of it, which has to "+
		"pass WebSockets on: %w", err)
}
