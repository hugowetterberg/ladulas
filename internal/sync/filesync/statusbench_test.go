package filesync_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
)

// statusBenchTree builds a parent folder shaped like a real ~/Projects:
// many projects of skewed sizes, one of them large, adding up to some
// 100k files. LADULAS_SYNC_BENCH_FILES scales the total.
func statusBenchTree(b *testing.B, root string) (projects, files int) {
	b.Helper()

	total := 100_000

	if s := os.Getenv("LADULAS_SYNC_BENCH_FILES"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil {
			b.Fatal(err)
		}

		total = n
	}

	// One project holds 40% of the files, the rest are spread over 150
	// projects whose sizes fall off with their rank.
	sizes := []int{total * 4 / 10}
	rest := total - sizes[0]

	const small = 150

	var weight float64
	for i := 1; i <= small; i++ {
		weight += 1 / float64(i)
	}

	for i := 1; i <= small; i++ {
		sizes = append(sizes, max(1, int(float64(rest)/weight/float64(i))))
	}

	for p, n := range sizes {
		for i := range n {
			rel := filepath.Join(fmt.Sprintf("proj%03d", p),
				fmt.Sprintf("d%02d", i%37), fmt.Sprintf("f%06d.txt", i))
			path := filepath.Join(root, rel)

			if i < 37 {
				err := os.MkdirAll(filepath.Dir(path), 0o755)
				if err != nil {
					b.Fatal(err)
				}
			}

			err := os.WriteFile(path, []byte(rel), 0o644)
			if err != nil {
				b.Fatal(err)
			}

			err = os.Chtimes(path, firstSyncBase, firstSyncBase)
			if err != nil {
				b.Fatal(err)
			}

			files++
		}
	}

	return len(sizes), files
}

// BenchmarkStatusLargeFolder measures what the desktop app's polling costs
// the daemon: GetSyncSummary, which the tray asks for every two seconds,
// and GetStatus, which the projects view asks for. Two paired daemons
// share a parent folder of some 150 projects and 100k files that both
// had before they met, as after a first sync.
func BenchmarkStatusLargeFolder(b *testing.B) {
	if testing.Short() {
		b.Skip("builds a 100k-file tree")
	}

	base := b.TempDir()
	rootA, rootB := filepath.Join(base, "a"), filepath.Join(base, "b")

	start := time.Now()
	projects, files := statusBenchTree(b, rootA)

	out, err := exec.Command("cp", "-a", rootA, rootB).CombinedOutput()
	if err != nil {
		b.Fatalf("copy: %v\n%s", err, out)
	}

	b.Logf("built %d projects, %d files in %s", projects, files, time.Since(start))

	a := startPeerAt(b, "a", rootA, filesync.Options{})
	peerB := startPeerAt(b, "b", rootB, filesync.Options{})

	pairAll(b, a, peerB)

	deadline := time.Now().Add(10 * time.Minute)

	for {
		done := true

		for _, p := range []*peer{a, peerB} {
			ready, err := p.Daemon.Sync().FolderReady(b.Context(), folderID)
			if err != nil {
				b.Fatal(err)
			}

			done = done && ready && p.connectedAndSettled(b)
		}

		if done {
			break
		}

		if time.Now().After(deadline) {
			b.Fatal("the daemons did not settle")
		}

		time.Sleep(500 * time.Millisecond)
	}

	b.Logf("settled after %s", time.Since(start))

	ctx := b.Context()

	idle := processCPU(b)

	time.Sleep(time.Second)
	b.Logf("both daemons idle: %s of CPU per second", processCPU(b)-idle)

	b.Run("GetSyncSummary", func(b *testing.B) {
		benchCPU(b, func() {
			res, err := a.Client.Status.GetSyncSummary(ctx, &localv1.GetSyncSummaryRequest{})
			if err != nil {
				b.Fatal(err)
			}

			if res.GetSyncingProjects() != 0 {
				b.Fatalf("%d projects syncing", res.GetSyncingProjects())
			}
		})
	})

	b.Run("GetStatus", func(b *testing.B) {
		benchCPU(b, func() {
			res, err := a.Client.Status.GetStatus(ctx, &localv1.GetStatusRequest{})
			if err != nil {
				b.Fatal(err)
			}

			if n := len(res.GetFolders()[0].GetProjects()); n != projects {
				b.Fatalf("%d projects, want %d", n, projects)
			}
		})
	})
}

// benchCPU runs call in a benchmark loop and also reports the CPU time
// the process spent per call, cpu-ms/op: the daemons run in the test
// process, so it counts the work a call sets off in the background as
// well as the call itself. The work still running when the loop ends is
// given a moment to finish.
func benchCPU(b *testing.B, call func()) {
	b.Helper()

	start := processCPU(b)

	for b.Loop() {
		call()
	}

	time.Sleep(200 * time.Millisecond)

	used := processCPU(b) - start
	b.ReportMetric(float64(used)/float64(time.Millisecond)/float64(b.N), "cpu-ms/op")
}

// processCPU is the user and system CPU time the process has used.
func processCPU(b *testing.B) time.Duration {
	b.Helper()

	var ru syscall.Rusage

	err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
	if err != nil {
		b.Fatal(err)
	}

	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}
