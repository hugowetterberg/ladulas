package mcpserver

import (
	"context"
	"fmt"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// StatusReport is what status returns.
type StatusReport struct {
	Self       PeerRef         `json:"self"`
	Peers      []PeerOnline    `json:"peers"`
	Folders    []FolderSummary `json:"folders"`
	StaleLocks []StaleLock     `json:"stale_locks,omitempty" jsonschema:"git lock files older than a git command takes; ladulas-sync never removes them"` //nolint:lll // a struct tag cannot be split across lines
}

// PeerOnline is a paired peer and whether it is connected.
type PeerOnline struct {
	PeerRef

	State     string    `json:"state" jsonschema:"paired, pending or another pairing state"`
	Connected bool      `json:"connected"`
	LastSeen  time.Time `json:"last_seen,omitzero"`
}

// FolderSummary is a parent folder and its projects.
type FolderSummary struct {
	Folder   string           `json:"folder"`
	Path     string           `json:"path"`
	Prepared bool             `json:"prepared"`
	Projects []ProjectSummary `json:"projects"`
}

// ProjectSummary is a project's activity on this machine.
type ProjectSummary struct {
	Name          string     `json:"name"`
	State         string     `json:"state" jsonschema:"active (watched), inactive or dormant (scanned on a schedule), opted-out, paused (this machine stopped syncing it but keeps its copy) or unknown"` //nolint:lll // a struct tag cannot be split across lines
	LastActivity  time.Time  `json:"last_activity,omitzero"`
	NextScan      time.Time  `json:"next_scan,omitzero"`
	Demoted       []Demotion `json:"demoted,omitempty" jsonschema:"directories polled rather than watched, and why"`
	OpenConflicts int        `json:"open_conflicts,omitempty"`
}

// StaleLock is a lock file in a .git directory that has been there too
// long.
type StaleLock struct {
	Folder   string    `json:"folder"`
	Project  string    `json:"project"`
	Path     string    `json:"path"`
	Modified time.Time `json:"modified"`
}

func (s *Server) addStatusTools() {
	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:  "status",
		Title: "sync status",
		Description: "Show the peers and whether they are online, the parent folders and " +
			"their projects with their activity state, the directories that are demoted " +
			"to polling and why, open conflicts and stale git locks.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, s.status)
}

func (s *Server) status(
	ctx context.Context, _ *mcp.CallToolRequest, _ struct{},
) (*mcp.CallToolResult, StatusReport, error) {
	rep, err := s.opts.Status.Collect(ctx)
	if err != nil {
		return nil, StatusReport{}, fmt.Errorf("collect status: %w", err)
	}

	out := StatusReport{
		Self:    PeerRef{ID: s.opts.Peers.ID(), Name: s.opts.Peers.Name()},
		Peers:   []PeerOnline{},
		Folders: []FolderSummary{},
	}

	for _, p := range rep.Peers {
		out.Peers = append(out.Peers, PeerOnline{
			PeerRef:   PeerRef{ID: p.Peer.ID, Name: p.Peer.Name},
			State:     string(p.Peer.State()),
			Connected: p.Connected,
			LastSeen:  p.Peer.LastSeen,
		})
	}

	for _, f := range rep.Folders {
		fs := FolderSummary{
			Folder: f.FolderID, Path: f.Path, Prepared: f.Prepared,
			Projects: []ProjectSummary{},
		}

		for _, p := range f.Projects {
			// The root project, ".", is the folder's loose files:
			// left out while there are none.
			if p.Empty {
				continue
			}

			ps := ProjectSummary{
				Name:          p.Name,
				State:         string(p.State),
				LastActivity:  p.LastActivity,
				NextScan:      p.NextScan,
				OpenConflicts: p.OpenConflicts,
			}

			for _, d := range p.Demoted {
				ps.Demoted = append(ps.Demoted, demotion(d))
			}

			fs.Projects = append(fs.Projects, ps)
		}

		out.Folders = append(out.Folders, fs)
	}

	for _, l := range rep.StaleLocks {
		out.StaleLocks = append(out.StaleLocks, StaleLock{
			Folder: l.FolderID, Project: l.Project, Path: l.Path, Modified: l.Modified,
		})
	}

	return nil, out, nil
}
