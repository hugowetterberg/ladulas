package broker

import (
	"testing"
	"time"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

func TestRunningSessionsAreListedUntilTheyEnd(t *testing.T) {
	var r runningSessions

	now := time.Now()

	local, endLocal := r.track(&ladulasv1.MCPSessionOpen{Server: "grafana", Session: "s1"}, now)
	_, endRelayed := r.track(&ladulasv1.MCPSessionOpen{
		Server: "sentry", Session: "s2",
		Agent:            &ladulasv1.AgentContext{Machine: "horatio"},
		InitializeParams: []byte(`{"clientInfo":{"name":"claude-code"}}`),
	}, now.Add(time.Second))

	local.sawInitialize([]byte(`{"protocolVersion":"x","clientInfo":{"name":"codex"}}`))

	got := r.list()
	if len(got) != 2 ||
		got[0].GetServer() != "grafana" || got[0].GetClient() != "codex" || got[0].GetMachine() != "" ||
		got[1].GetMachine() != "horatio" || got[1].GetClient() != "claude-code" {
		t.Fatalf("sessions %v", got)
	}

	endLocal()
	endRelayed()

	if got := r.list(); len(got) != 0 {
		t.Errorf("ended sessions are listed: %v", got)
	}
}
