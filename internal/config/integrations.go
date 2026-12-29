package config

import (
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/envref"
)

// Integrations is the INBOUND half of the external world: how events reach
// agents, and how notifications get delivered.
//
// It carries no tool credentials. Agent tools are MCP servers under
// mcp_servers, and the engine never derives one from an integration block: they
// are opposite directions with different identities. A chat-enabled seat names
// its bot token twice (transport and tool server) pointing at ONE ${VAR}.
//
// Every block is a POINTER, and nil turns the integration off. An empty block
// is not the same: `ssh: {}` declares SSH with nothing overridden.
type Integrations struct {
	SSH *SSH `yaml:"ssh,omitempty" json:"ssh,omitempty" desc:"The engine's SSH certificate authority and the servers agents may reach with short-lived certificates it signs. Absent = disabled."`

	// CheckIntervalSeconds is how long a CONVERGED integration is trusted
	// before the loop reads it back, and so how long access somebody revoked by
	// hand at the third-party app goes unnoticed.
	//
	// It is the only thing that finds a revoked credential (every other cadence
	// retries something known wrong), so it trades against what a converged
	// pass COSTS at the vendor: O(seats x projects) requests per surface per
	// interval, tens for a small company, hundreds for a large one. Ten minutes
	// is the default because it is affordable at the large end. Zero takes the
	// default, not "never": a surface never read back would be reported healthy
	// for ever. Below [MinCheckInterval] is refused, not clamped.
	CheckIntervalSeconds int `yaml:"check_interval_seconds,omitempty" json:"check_interval_seconds,omitempty" desc:"How often a converged integration is read back, in seconds. 0 takes the default of 600; the floor is 60."`

	// Connections are the installed modules connected, each under a name of
	// its own beside the engine's integrations. See [Connection].
	Connections map[string]Connection `yaml:",inline" json:"-"`
}

// MinCheckInterval is the floor under [Integrations.CheckIntervalSeconds].
//
// One minute, which is four of the loop's own ticks — below that the interval
// stops being a schedule and becomes the tick rate, and a converged company
// would spend O(seats x projects) requests a minute at every vendor for ever
// to shorten a detection window nobody is watching.
const MinCheckInterval = time.Minute

// DefaultCheckInterval is what an unset [Integrations.CheckIntervalSeconds]
// means.
//
// Restated here rather than imported from internal/integration, since config
// is the leaf every other package depends on, and asserted equal to integration.DefaultSchedule.Settled by a
// test.
const DefaultCheckInterval = 10 * time.Minute

// CheckInterval is how long a converged integration is trusted.
func (i *Integrations) CheckInterval() time.Duration {
	if i == nil || i.CheckIntervalSeconds <= 0 {
		return DefaultCheckInterval
	}
	return time.Duration(i.CheckIntervalSeconds) * time.Second
}

func (i *Integrations) validate(path Path) error {
	var p problems

	// A CHECK INTERVAL BELOW THE FLOOR IS REFUSED RATHER THAN CLAMPED.
	// Silently raising it would leave a document saying one thing and a loop
	// doing another, and the likeliest way to get here is a value typed in
	// seconds by somebody who meant minutes — which a clamp hides and this
	// says out loud. Zero is not a value: it is the field being unset.
	if secs := i.CheckIntervalSeconds; secs != 0 {
		if d := time.Duration(secs) * time.Second; d < MinCheckInterval {
			p.add(at(path, "check_interval_seconds"), ErrUnknownValue,
				"%d is below the floor of %d: a converged pass costs one read "+
					"per seat and per project at every vendor, so an interval "+
					"this short spends that every minute for ever. Leave it "+
					"unset for the default of %d",
				secs, int(MinCheckInterval.Seconds()), int(DefaultCheckInterval.Seconds()))
		}
	}

	if i.SSH != nil {
		p.wrap(i.SSH.validate(at(path, "ssh")))
	}
	return p.err()
}

// hasHTTPScheme reports a URL the clients can actually use, treating a
// value that still carries a ${VAR} as unknown rather than wrong.
func hasHTTPScheme(url string) bool {
	return strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "https://") ||
		envref.Has(url)
}
