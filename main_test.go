package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/rogpeppe/go-internal/testscript"
)

var update = flag.Bool("update", false, "update testscript golden files")

func TestMain(m *testing.M) {
	testscript.Main(m, map[string]func(){"modgraph": main})
}

func TestScripts(t *testing.T) {
	testscript.Run(t, testscript.Params{
		Dir:             "testdata",
		ContinueOnError: true,
		UpdateScripts:   *update,
	})
}

func buildTestState(edges [][2]string) *state {
	s := newState()
	for _, e := range edges {
		s.add(e[0], e[1])
	}
	return s
}

func computeReachability(deps map[string][]string, nodes []string) map[string]map[string]bool {
	reach := make(map[string]map[string]bool, len(nodes))
	for _, start := range nodes {
		seen := make(map[string]bool)
		queue := slices.Clone(deps[start])
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			if seen[cur] {
				continue
			}
			seen[cur] = true
			queue = append(queue, deps[cur]...)
		}
		reach[start] = seen
	}
	return reach
}

func canReachWithoutEdge(deps map[string][]string, u, v string) bool {
	seen := make(map[string]bool)
	var queue []string
	for _, next := range deps[u] {
		if next != v {
			queue = append(queue, next)
		}
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur == v {
			return true
		}
		if seen[cur] {
			continue
		}
		seen[cur] = true
		for _, next := range deps[cur] {
			if cur == u && next == v {
				continue
			}
			queue = append(queue, next)
		}
	}
	return false
}

func sortedAdjacency(s *state) map[string][]string {
	out := make(map[string][]string, len(s.deps))
	for k, v := range s.deps {
		if len(v) == 0 {
			continue
		}
		c := slices.Clone(v)
		slices.Sort(c)
		out[k] = c
	}
	return out
}

func TestTransitiveReduction_ReachabilityAndMinimality(t *testing.T) {
	denseEdges := make([][2]string, 0, 30)
	for i := range 10 {
		u := fmt.Sprintf("m%02d", i)
		for j := i + 1; j < 10; j++ {
			if (i+j)%2 == 0 || j == i+1 {
				denseEdges = append(denseEdges, [2]string{u, fmt.Sprintf("m%02d", j)})
			}
		}
	}
	// Add back-edges forming multiple overlapping cycles.
	denseEdges = append(denseEdges,
		[2]string{"m03", "m00"},
		[2]string{"m06", "m02"},
		[2]string{"m09", "m05"},
		[2]string{"m09", "m00"},
	)

	cases := []struct {
		name  string
		edges [][2]string
	}{
		{
			name: "acyclic_diamond",
			edges: [][2]string{
				{"a", "b"},
				{"b", "c"},
				{"a", "c"},
			},
		},
		{
			name: "diamond_into_cycle",
			edges: [][2]string{
				{"a", "b"},
				{"a", "c"},
				{"b", "c"},
				{"c", "b"},
			},
		},
		{
			name: "nopath_cache_poison",
			edges: [][2]string{
				{"a", "b"},
				{"a", "d"},
				{"b", "a"},
				{"x", "b"},
				{"x", "d"},
			},
		},
		{
			name: "detached_node",
			edges: [][2]string{
				{"a", "b"},
				{"b", "a"},
				{"a", "d"},
			},
		},
		{
			name: "k3_complete_cycle",
			edges: [][2]string{
				{"a", "b"},
				{"a", "c"},
				{"b", "a"},
				{"b", "c"},
				{"c", "a"},
				{"c", "b"},
			},
		},
		{
			name: "isolated_self_loop",
			edges: [][2]string{
				{"a", "a"},
			},
		},
		{
			name: "redundant_self_loop",
			edges: [][2]string{
				{"a", "a"},
				{"a", "b"},
				{"b", "a"},
			},
		},
		{
			name:  "dense_10_node_cyclic",
			edges: denseEdges,
		},
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := buildTestState(tc.edges)
			nodes := slices.Sorted(maps.Keys(s.seen))
			reachBefore := computeReachability(s.deps, nodes)

			s.transitiveReduction(logger, false)
			reachAfter := computeReachability(s.deps, nodes)

			if !reflect.DeepEqual(reachBefore, reachAfter) {
				t.Fatalf("reachability changed after reduction:\nbefore: %v\nafter:  %v\nreduced deps: %v",
					reachBefore, reachAfter, s.deps)
			}

			for u, ds := range s.deps {
				for _, v := range ds {
					if canReachWithoutEdge(s.deps, u, v) {
						t.Fatalf("redundant edge (%s -> %s) remained in reduced graph: %v", u, v, s.deps)
					}
				}
			}

			rev := slices.Clone(tc.edges)
			slices.Reverse(rev)
			sRev := buildTestState(rev)
			sRev.transitiveReduction(logger, false)

			adj1 := sortedAdjacency(s)
			adj2 := sortedAdjacency(sRev)
			if !reflect.DeepEqual(adj1, adj2) {
				t.Fatalf("reduction depended on edge insertion order:\nforward: %v\nreverse: %v", adj1, adj2)
			}
		})
	}
}

func TestFindCycles_SelfLoop(t *testing.T) {
	s := buildTestState([][2]string{{"a", "a"}})
	got := s.findCycles()
	want := [][]string{{"a", "a"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("findCycles() = %v, want %v", got, want)
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) {
	return 0, errors.New("boom read error")
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) {
	return 0, errors.New("boom write error")
}

func TestRun_CLIAndEdgeCases(t *testing.T) {
	t.Run("missing_prefix", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := run(nil, strings.NewReader(""), &out, &errBuf)
		if code != 1 {
			t.Fatalf("got exit %d, want 1; stderr=%s", code, errBuf.String())
		}
		if !strings.Contains(errBuf.String(), "Must provide -prefix") {
			t.Fatalf("unexpected stderr: %s", errBuf.String())
		}
	})

	t.Run("prefix_missing_trailing_slash", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		in := "github.com/example/a github.com/example/b\n"
		code := run([]string{"-prefix", "github.com/example"}, strings.NewReader(in), &out, &errBuf)
		if code != 1 {
			t.Fatalf("got exit %d, want 1; stderr=%s", code, errBuf.String())
		}
		if !strings.Contains(errBuf.String(), "ensure -prefix ends with '/'") {
			t.Fatalf("unexpected stderr: %s", errBuf.String())
		}
	})

	t.Run("prefix_with_scheme", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := run([]string{"-prefix", "https://github.com/example/"}, strings.NewReader(""), &out, &errBuf)
		if code != 1 {
			t.Fatalf("got exit %d, want 1; stderr=%s", code, errBuf.String())
		}
		if !strings.Contains(errBuf.String(), "omit URL scheme") {
			t.Fatalf("unexpected stderr: %s", errBuf.String())
		}
	})

	t.Run("prefix_unsafe_chars", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := run([]string{"-prefix", `github.com/example/"`}, strings.NewReader(""), &out, &errBuf)
		if code != 1 {
			t.Fatalf("got exit %d, want 1; stderr=%s", code, errBuf.String())
		}
		if !strings.Contains(errBuf.String(), "unsafe characters") {
			t.Fatalf("unexpected stderr: %s", errBuf.String())
		}
	})

	t.Run("help_flag", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := run([]string{"-h"}, strings.NewReader(""), &out, &errBuf)
		if code != 0 {
			t.Fatalf("got exit %d, want 0; stderr=%s", code, errBuf.String())
		}
		if !strings.Contains(errBuf.String(), "Usage of modgraph:") {
			t.Fatalf("expected usage in stderr, got: %s", errBuf.String())
		}
	})

	t.Run("unknown_flag", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := run([]string{"-bogus"}, strings.NewReader(""), &out, &errBuf)
		if code != 2 {
			t.Fatalf("got exit %d, want 2; stderr=%s", code, errBuf.String())
		}
	})

	t.Run("invalid_lines_and_unsafe_paths_skipped", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		in := strings.Join([]string{
			"",
			"malformed-no-space",
			"too many spaces here",
			`github.com/example/bad"node github.com/example/b`,
			"github.com/example/a;click github.com/example/b",
			"github.com/example/a github.com/example/b",
		}, "\n")
		code := run([]string{"-prefix", "github.com/example/"}, strings.NewReader(in), &out, &errBuf)
		if code != 0 {
			t.Fatalf("got exit %d, want 0; stderr=%s", code, errBuf.String())
		}
		stderr := errBuf.String()
		if !strings.Contains(stderr, "Invalid line: expected one space") {
			t.Fatalf("expected invalid line warning, got: %s", stderr)
		}
		if !strings.Contains(stderr, "Invalid module path") {
			t.Fatalf("expected invalid module path warning, got: %s", stderr)
		}
		if strings.Contains(out.String(), `bad"node`) || strings.Contains(out.String(), "a;click") {
			t.Fatalf("unsafe module leaked into stdout:\n%s", out.String())
		}
		if !strings.Contains(out.String(), "\ta --> b\n") {
			t.Fatalf("expected valid edge a --> b in stdout:\n%s", out.String())
		}
	})

	t.Run("scanner_read_error", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := run([]string{"-prefix", "github.com/example/"}, failingReader{}, &out, &errBuf)
		if code != 1 {
			t.Fatalf("got exit %d, want 1; stderr=%s", code, errBuf.String())
		}
		if !strings.Contains(errBuf.String(), "Failed to read input") {
			t.Fatalf("expected Failed to read input, got: %s", errBuf.String())
		}
	})

	t.Run("stdout_write_error", func(t *testing.T) {
		var errBuf bytes.Buffer
		in := "github.com/example/a github.com/example/b\n" +
			"github.com/example/b github.com/example/b/v2\n"
		code := run([]string{"-prefix", "github.com/example/"}, strings.NewReader(in), failingWriter{}, &errBuf)
		if code != 1 {
			t.Fatalf("got exit %d, want 1; stderr=%s", code, errBuf.String())
		}
		if !strings.Contains(errBuf.String(), "Failed to write output") {
			t.Fatalf("expected Failed to write output, got: %s", errBuf.String())
		}
	})

	t.Run("empty_stdin", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := run([]string{"-prefix", "github.com/example/"}, strings.NewReader(""), &out, &errBuf)
		if code != 0 {
			t.Fatalf("got exit %d, want 0; stderr=%s", code, errBuf.String())
		}
		if out.Len() != 0 {
			t.Fatalf("expected empty stdout, got: %q", out.String())
		}
	})

	t.Run("verbose_logs", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		in := strings.Join([]string{
			"github.com/other/x github.com/example/a",
			"github.com/example/a github.com/example/b",
			"github.com/example/b github.com/example/c",
			"github.com/example/a github.com/example/c",
		}, "\n")
		code := run([]string{"-v", "-prefix", "github.com/example/"}, strings.NewReader(in), &out, &errBuf)
		if code != 0 {
			t.Fatalf("got exit %d, want 0; stderr=%s", code, errBuf.String())
		}
		stderr := errBuf.String()
		for _, want := range []string{
			"Prefix mismatch",
			"Scanned lines",
			"Excluding transitive edge",
			"Skipping repo with single module",
		} {
			if !strings.Contains(stderr, want) {
				t.Fatalf("expected %q in verbose stderr:\n%s", want, stderr)
			}
		}
	})

	t.Run("versioned_modules_collapsed", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		in := strings.Join([]string{
			"github.com/example/foo@v1.2.3 github.com/example/bar@v0.4.5",
			"github.com/example/foo@v1.3.0 github.com/example/bar@v0.4.6",
		}, "\n")
		code := run([]string{"-prefix", "github.com/example/"}, strings.NewReader(in), &out, &errBuf)
		if code != 0 {
			t.Fatalf("got exit %d, want 0; stderr=%s", code, errBuf.String())
		}
		want := "\tbar\n" +
			"\tclick bar href \"https://github.com/example/bar\"\n" +
			"\tfoo --> bar\n" +
			"\tclick foo href \"https://github.com/example/foo\"\n"
		if out.String() != want {
			t.Fatalf("stdout mismatch:\ngot:\n%s\nwant:\n%s", out.String(), want)
		}
	})

	t.Run("subgraph_id_collision", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		in := strings.Join([]string{
			"github.com/example/baz github.com/example/baz/v2",
			"github.com/example/baz-repo github.com/example/baz",
		}, "\n")
		code := run([]string{"-prefix", "github.com/example/"}, strings.NewReader(in), &out, &errBuf)
		if code != 0 {
			t.Fatalf("got exit %d, want 0; stderr=%s", code, errBuf.String())
		}
		if !strings.Contains(out.String(), "\tsubgraph baz-repo-subgraph[baz]\n") {
			t.Fatalf("expected collision-avoiding subgraph ID in stdout:\n%s", out.String())
		}
		if !strings.Contains(out.String(), "\tclass baz-repo-subgraph outline\n") {
			t.Fatalf("expected outline class on baz-repo-subgraph:\n%s", out.String())
		}
	})
}

func makeBenchmarkEdges(n int) [][2]string {
	edges := make([][2]string, 0, n*4)
	for i := range n {
		u := fmt.Sprintf("mod%03d", i)
		for step := 1; step <= 3; step++ {
			if i+step < n {
				edges = append(edges, [2]string{u, fmt.Sprintf("mod%03d", i+step)})
			}
		}
		if i > 0 && i%10 == 0 {
			edges = append(edges, [2]string{u, fmt.Sprintf("mod%03d", i-10)})
		}
	}
	return edges
}

func BenchmarkTransitiveReduction(b *testing.B) {
	edges := makeBenchmarkEdges(50)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		s := buildTestState(edges)
		s.transitiveReduction(logger, false)
	}
}

func BenchmarkFindCycles(b *testing.B) {
	edges := makeBenchmarkEdges(50)
	s := buildTestState(edges)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = s.findCycles()
	}
}
