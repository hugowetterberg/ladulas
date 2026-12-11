package broker

import (
	"testing"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// TestSocketClearsTheProof: a program on the broker's socket cannot say an
// agent machine was proven, on an exec or on an MCP session's opening.
func TestSocketClearsTheProof(t *testing.T) {
	exec := &ladulasv1.ExecRequest{Agent: &ladulasv1.AgentContext{Machine: "horatio", MachineProven: true}}
	open := &ladulasv1.MCPSessionRequest{Frame: &ladulasv1.MCPSessionRequest_Open{
		Open: &ladulasv1.MCPSessionOpen{Agent: &ladulasv1.AgentContext{Machine: "horatio", MachineProven: true}},
	}}

	unprove(exec)
	unprove(open)
	unprove(&ladulasv1.ExecRequest{})

	if exec.GetAgent().GetMachineProven() {
		t.Error("an exec kept its proof")
	}

	if open.GetOpen().GetAgent().GetMachineProven() {
		t.Error("an MCP session's opening kept its proof")
	}

	if exec.GetAgent().GetMachine() != "horatio" {
		t.Error("the machine's name was lost with its proof")
	}
}
