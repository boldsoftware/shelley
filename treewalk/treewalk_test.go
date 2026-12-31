package treewalk

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func isAgentsMD(name string) bool { return strings.EqualFold(name, "AGENTS.md") }

// tree makes files (slash-separated, relative) under a new temp dir and
// returns the dir.
func tree(t *testing.T, files ...string) string {
	root := t.TempDir()
	for _, f := range files {
		p := filepath.Join(root, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func rel(t *testing.T, root string, paths []string) []string {
	var out []string
	for _, p := range paths {
		r, err := filepath.Rel(root, p)
		if err != nil {
			t.Error(err)
			continue
		}
		out = append(out, filepath.ToSlash(r))
	}
	return out
}

func TestFind(t *testing.T) {
	synctest.Test(t, testFind)
}

func testFind(t *testing.T) {
	var wk Walker
	root := tree(t,
		"AGENTS.md",
		"b/agents.md",
		"b/c/AGENTS.md",
		"b/A/AGENTS.md",
		"b/README.md",
		"a/AGENTS.md",
		"a/x/y/AGENTS.md",
		".hidden/AGENTS.md",
		"node_modules/p/AGENTS.md",
		"vendor/p/AGENTS.md",
	)
	got := rel(t, root, wk.Find(context.Background(), root, isAgentsMD))
	// filepath.WalkDir's order: b/A/ before b/agents.md, b/c/ after it.
	want := []string{"AGENTS.md", "a/AGENTS.md", "a/x/y/AGENTS.md", "b/A/AGENTS.md", "b/agents.md", "b/c/AGENTS.md"}
	if !slices.Equal(got, want) {
		t.Errorf("Find = %q, want %q", got, want)
	}
}

// TestFindHiddenRoot: the skipped names apply below root, not to root itself.
func TestFindHiddenRoot(t *testing.T) {
	synctest.Test(t, testFindHiddenRoot)
}

func testFindHiddenRoot(t *testing.T) {
	var wk Walker
	root := filepath.Join(tree(t, ".config/vendor/AGENTS.md"), ".config", "vendor")
	if got := rel(t, root, wk.Find(context.Background(), root, isAgentsMD)); !slices.Equal(got, []string{"AGENTS.md"}) {
		t.Errorf("Find = %q", got)
	}
}

// fakeReadDir makes listing a directory in delays wait that long, or, with a
// delay of 0, until release is called, as macOS does with ~/Documents while
// it waits on the user to answer a permission dialog. It counts each
// directory's listings. Call it in a synctest bubble, and restoreReadDir
// outside it.
func fakeReadDir(delays map[string]time.Duration) (release func(), count func(dir string) int) {
	unblock := make(chan struct{})
	var mu sync.Mutex
	counts := map[string]int{}
	readDir = func(dir string) ([]fs.DirEntry, error) {
		mu.Lock()
		counts[dir]++
		mu.Unlock()
		if d, ok := delays[dir]; ok && d == 0 {
			<-unblock
		} else {
			time.Sleep(d)
		}
		return os.ReadDir(dir)
	}
	return sync.OnceFunc(func() { close(unblock) }), func(dir string) int {
		mu.Lock()
		defer mu.Unlock()
		return counts[dir]
	}
}

// workers returns the number of goroutines walking.
func workers() int {
	buf := make([]byte, 1<<20)
	return strings.Count(string(buf[:runtime.Stack(buf, true)]), "treewalk.(*walk).work(")
}

// restoreReadDir restores readDir once the bubble's goroutines, which can be
// listing directories after the test function returns, have exited.
func restoreReadDir(t *testing.T) { t.Cleanup(func() { readDir = os.ReadDir }) }

func TestFindMovesOnFromStalledDirectory(t *testing.T) {
	var wk Walker
	restoreReadDir(t)
	synctest.Test(t, func(t *testing.T) {
		root := tree(t, "a/AGENTS.md", "b/AGENTS.md", "b/c/AGENTS.md", "c/AGENTS.md")
		b := filepath.Join(root, "b")
		release, count := fakeReadDir(map[string]time.Duration{b: 0})
		defer release()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()

		start := time.Now()
		got := rel(t, root, wk.Find(ctx, root, isAgentsMD))
		if want := []string{"a/AGENTS.md", "c/AGENTS.md"}; !slices.Equal(got, want) {
			t.Errorf("Find = %q, want %q", got, want)
		}
		if took, limit := time.Since(start), stallAfter*5/4; took > limit {
			t.Errorf("Find took %v; want at most %v", took, limit)
		}

		// While b's listing hangs, other walks skip b without waiting, and
		// without another listing stuck behind the first.
		start = time.Now()
		got = rel(t, root, wk.Find(ctx, root, isAgentsMD))
		if want := []string{"a/AGENTS.md", "c/AGENTS.md"}; !slices.Equal(got, want) {
			t.Errorf("second Find = %q, want %q", got, want)
		}
		if took := time.Since(start); took != 0 {
			t.Errorf("second Find took %v; want no wait", took)
		}
		if n := count(b); n != 1 {
			t.Errorf("b listed %d times; want 1", n)
		}

		// Once the user answers, walks list b again.
		release()
		synctest.Wait()
		if n := wk.started.Len(); n != 0 {
			t.Errorf("%d listings under way after b's listing returned; want none", n)
		}
		got = rel(t, root, wk.Find(ctx, root, isAgentsMD))
		if want := []string{"a/AGENTS.md", "b/AGENTS.md", "b/c/AGENTS.md", "c/AGENTS.md"}; !slices.Equal(got, want) {
			t.Errorf("Find after release = %q, want %q", got, want)
		}
	})
}

// TestFindSharesListing: walks that reach a directory at once, as the
// guidance and skills walks of a new conversation do, list it once.
func TestFindSharesListing(t *testing.T) {
	var wk Walker
	for _, tt := range []struct {
		name  string
		delay time.Duration // of b's listing; 0 stalls it
		want  []string
	}{
		{"slow", stallAfter / 2, []string{"a/AGENTS.md", "b/AGENTS.md"}},
		{"stalled", 0, []string{"a/AGENTS.md"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			restoreReadDir(t)
			synctest.Test(t, func(t *testing.T) {
				// c keeps the walks busy, so they don't wait on b to the deadline.
				root := tree(t, "a/AGENTS.md", "b/AGENTS.md", "c/d")
				b := filepath.Join(root, "b")
				release, count := fakeReadDir(map[string]time.Duration{b: tt.delay})
				defer release()
				var wg sync.WaitGroup
				for range 2 {
					wg.Go(func() {
						got := rel(t, root, wk.Find(context.Background(), root, isAgentsMD))
						if !slices.Equal(got, tt.want) {
							t.Errorf("Find = %q, want %q", got, tt.want)
						}
					})
				}
				wg.Wait()
				if n := count(b); n != 1 {
					t.Errorf("b listed %d times; want 1", n)
				}
				// Only the listing of b, if it's stalled, outlives the walks,
				// with the worker that joined it waiting on it.
				synctest.Wait()
				want := 0
				if tt.delay == 0 {
					want = 2
				}
				if n := workers(); n != want {
					t.Errorf("%d workers left; want %d", n, want)
				}
			})
		})
	}
}

// TestFindWaitsOnLastListing: with no other directory to list, Find waits
// on a slow one until ctx is done.
func TestFindWaitsOnLastListing(t *testing.T) {
	var wk Walker
	for _, tt := range []struct {
		name  string
		files []string
		slow  string
		took  time.Duration // for the slow listing; 0 never returns
		want  []string
	}{
		{"root", []string{"a/AGENTS.md"}, ".", time.Second, []string{"a/AGENTS.md"}},
		// agents.md is found already, so it isn't left to list.
		{"file after", []string{"B/AGENTS.md", "agents.md"}, "B", time.Second, []string{"B/AGENTS.md", "agents.md"}},
		{"file after stalled", []string{"x/B/AGENTS.md", "x/agents.md"}, "x/B", 0, []string{"x/agents.md"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			restoreReadDir(t)
			synctest.Test(t, func(t *testing.T) {
				root := tree(t, tt.files...)
				release, _ := fakeReadDir(map[string]time.Duration{filepath.Join(root, tt.slow): 0})
				defer release()
				const deadline = 2 * time.Second
				ctx, cancel := context.WithTimeout(context.Background(), deadline)
				defer cancel()
				wantTook := deadline
				if tt.took != 0 {
					time.AfterFunc(tt.took, release)
					wantTook = tt.took
				}

				start := time.Now()
				got := rel(t, root, wk.Find(ctx, root, isAgentsMD))
				if !slices.Equal(got, tt.want) {
					t.Errorf("Find = %q, want %q", got, tt.want)
				}
				if took := time.Since(start); took != wantTook {
					t.Errorf("Find took %v; want %v", took, wantTook)
				}
			})
		})
	}
}

// TestFindJoinsStalledLastListing: a walk that reaches a stalled listing
// with no other directory to list waits on it too.
func TestFindJoinsStalledLastListing(t *testing.T) {
	var wk Walker
	restoreReadDir(t)
	synctest.Test(t, func(t *testing.T) {
		root := tree(t, "b/AGENTS.md")
		b := filepath.Join(root, "b")
		release, count := fakeReadDir(map[string]time.Duration{b: 0})
		time.AfterFunc(2*stallAfter, release)
		var wg sync.WaitGroup
		for _, after := range []time.Duration{0, stallAfter * 3 / 2} {
			wg.Go(func() {
				time.Sleep(after)
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				got := rel(t, root, wk.Find(ctx, root, isAgentsMD))
				if want := []string{"b/AGENTS.md"}; !slices.Equal(got, want) {
					t.Errorf("Find from %v = %q, want %q", after, got, want)
				}
			})
		}
		wg.Wait()
		if n := count(b); n != 1 {
			t.Errorf("b listed %d times; want 1", n)
		}
	})
}

// TestFindWaitsOnSlowListings: only a listing that takes stallAfter is left
// out, however the slower ones fall between Find's checks.
func TestFindWaitsOnSlowListings(t *testing.T) {
	var wk Walker
	restoreReadDir(t)
	synctest.Test(t, func(t *testing.T) {
		root := tree(t, "a/AGENTS.md", "b/AGENTS.md", "c/AGENTS.md")
		fakeReadDir(map[string]time.Duration{
			filepath.Join(root, "a"): stallAfter / 3,
			filepath.Join(root, "b"): stallAfter - 1,
			filepath.Join(root, "c"): stallAfter - 1,
		})
		got := rel(t, root, wk.Find(context.Background(), root, isAgentsMD))
		if want := []string{"a/AGENTS.md", "b/AGENTS.md", "c/AGENTS.md"}; !slices.Equal(got, want) {
			t.Errorf("Find = %q, want %q", got, want)
		}
	})
}

func TestFindReturnsAtDeadline(t *testing.T) {
	var wk Walker
	restoreReadDir(t)
	synctest.Test(t, func(t *testing.T) {
		root := tree(t, "a/AGENTS.md", "b/AGENTS.md")
		release, _ := fakeReadDir(map[string]time.Duration{filepath.Join(root, "b"): 0})
		defer release()
		ctx, cancel := context.WithTimeout(context.Background(), stallAfter/2)
		defer cancel()

		start := time.Now()
		got := rel(t, root, wk.Find(ctx, root, isAgentsMD))
		if want := []string{"a/AGENTS.md"}; !slices.Equal(got, want) {
			t.Errorf("Find = %q, want %q", got, want)
		}
		if took := time.Since(start); took != stallAfter/2 {
			t.Errorf("Find took %v; want %v", took, stallAfter/2)
		}
	})
}

func TestFindDoneContext(t *testing.T) {
	var wk Walker
	restoreReadDir(t)
	synctest.Test(t, func(t *testing.T) {
		root := tree(t, "AGENTS.md")
		_, count := fakeReadDir(nil)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if got := wk.Find(ctx, root, isAgentsMD); got != nil {
			t.Errorf("Find = %q, want nothing", got)
		}
		if n := count(root); n != 0 {
			t.Errorf("root listed %d times; want 0", n)
		}
	})
}

// TestFindJoinsListingFromAnotherBubble: a walk can join a listing started
// in a synctest bubble it isn't in, as server tests' walks of their shared
// working directory do.
func TestFindJoinsListingFromAnotherBubble(t *testing.T) {
	restoreReadDir(t)
	root := tree(t, "b/AGENTS.md")
	b := filepath.Join(root, "b")
	release, count := fakeReadDir(map[string]time.Duration{b: 0})
	want := []string{"b/AGENTS.md"}
	outside := make(chan []string)
	go func() {
		for count(b) == 0 {
			runtime.Gosched()
		}
		go func() { outside <- rel(t, root, Find(context.Background(), root, isAgentsMD)) }()
		for !joined() {
			runtime.Gosched()
		}
		release()
	}()
	synctest.Test(t, func(t *testing.T) {
		if got := rel(t, root, Find(context.Background(), root, isAgentsMD)); !slices.Equal(got, want) {
			t.Errorf("Find in the bubble = %q, want %q", got, want)
		}
	})
	if got := <-outside; !slices.Equal(got, want) {
		t.Errorf("Find outside it = %q, want %q", got, want)
	}
	if n := count(b); n != 1 {
		t.Errorf("b listed %d times; want 1", n)
	}
}

// joined reports whether a walk waits on another's listing.
func joined() bool {
	buf := make([]byte, 1<<20)
	return strings.Contains(string(buf[:runtime.Stack(buf, true)]), "sync.(*WaitGroup).Wait(")
}
