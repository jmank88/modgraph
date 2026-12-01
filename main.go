package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"iter"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
)

// main runs the modgraph CLI with standard OS arguments and streams.
func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("modgraph", flag.ContinueOnError)
	fs.SetOutput(stderr)
	prefix := fs.String("prefix", "", "prefix to filter")
	verbose := fs.Bool("v", false, "verbose mode")
	detectCycles := fs.Bool("detect-cycles", false,
		"fail if the module-name graph (versions collapsed) contains cycles")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	logger := slog.Default()
	if stderr != os.Stderr {
		logger = slog.New(slog.NewTextHandler(stderr, nil))
	}

	if *prefix == "" {
		logger.Error("Must provide -prefix")
		return 1
	}
	if strings.HasPrefix(*prefix, "http://") || strings.HasPrefix(*prefix, "https://") {
		logger.Error("Invalid -prefix: omit URL scheme", "prefix", *prefix)
		return 1
	}
	if !isSafePrefix(*prefix) {
		logger.Error("Invalid -prefix: contains unsafe characters", "prefix", *prefix)
		return 1
	}

	deps := newState()
	var scanErr error
	for mod, dep := range scanDeps(stdin, logger, *verbose, &scanErr) {
		if !strings.HasPrefix(mod, *prefix) || !strings.HasPrefix(dep, *prefix) {
			if *verbose {
				logger.Info("Prefix mismatch", "mod", mod, "dep", dep, "prefix", *prefix)
			}
			continue
		}

		modPath, depPath := strings.TrimPrefix(mod, *prefix), strings.TrimPrefix(dep, *prefix)
		if modPath == "" || depPath == "" || strings.HasPrefix(modPath, "/") || strings.HasPrefix(depPath, "/") {
			logger.Error("Invalid trimmed module path: ensure -prefix ends with '/'", "prefix", *prefix, "mod", mod, "dep", dep)
			return 1
		}
		deps.add(modPath, depPath)
	}
	if scanErr != nil {
		logger.Error("Failed to read input", "err", scanErr)
		return 1
	}

	if *detectCycles {
		cycles := deps.findCycles()
		for _, c := range cycles {
			logger.Error("Cycle detected", "path", strings.Join(c, " -> "))
		}
		if len(cycles) > 0 {
			return 2
		}
	}

	deps.transitiveReduction(logger, *verbose)

	var out strings.Builder
	for m, ds := range deps.depsSorted() {
		if len(ds) == 0 {
			fmt.Fprintf(&out, "\t%s\n", m)
		} else {
			slices.Sort(ds)
			for _, d := range ds {
				fmt.Fprintf(&out, "\t%s --> %s\n", m, d)
			}
		}
		repo, _, _ := strings.Cut(m, "/")
		fmt.Fprintf(&out, "\tclick %s href \"https://%s%s\"\n", m, *prefix, repo)
	}

	var subgraphs []string
	for repo, mods := range deps.reposSorted() {
		if len(mods) <= 1 {
			if *verbose {
				logger.Info("Skipping repo with single module", "repo", repo, "mods", mods)
			}
			continue
		}
		sgID := repo + "-repo"
		for {
			if _, exists := deps.seen[sgID]; !exists {
				break
			}
			sgID += "-subgraph"
		}
		subgraphs = append(subgraphs, sgID)

		slices.Sort(mods)
		fmt.Fprintf(&out, "\n\tsubgraph %s[%s]\n", sgID, repo)
		for _, mod := range mods {
			fmt.Fprintf(&out, "\t\t %s\n", mod)
		}
		fmt.Fprintln(&out, "\tend")
		fmt.Fprintf(&out, "\tclick %s href \"https://%s%s\"\n", sgID, *prefix, repo)
	}

	if len(subgraphs) > 0 {
		fmt.Fprintln(&out, "\n\tclassDef outline stroke-dasharray:6,fill:none;")
		fmt.Fprintf(&out, "\tclass %s outline\n", strings.Join(subgraphs, ","))
	}
	if _, err := io.WriteString(stdout, out.String()); err != nil {
		logger.Error("Failed to write output", "err", err)
		return 1
	}
	return 0
}

// isSafePrefix reports whether s matches ^[A-Za-z0-9._~:/-]+$.
func isSafePrefix(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		switch {
		case isAlphaNum, c == '.', c == '_', c == '~', c == ':', c == '/', c == '-':
		default:
			return false
		}
	}
	return true
}

// isSafeModPath reports whether s matches ^[A-Za-z0-9._~/-]+$.
func isSafeModPath(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		switch {
		case isAlphaNum, c == '.', c == '_', c == '~', c == '/', c == '-':
		default:
			return false
		}
	}
	return true
}

// scanDeps returns parsed modules from go mod graph output
// Example: module@version dep-module@version
func scanDeps(r io.Reader, logger *slog.Logger, verbose bool, scanErr *error) iter.Seq2[string, string] {
	return func(yield func(string, string) bool) {
		scanner := bufio.NewScanner(r)
		scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		var total, invalid int
		for scanner.Scan() {
			total++
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			parts := strings.Split(line, " ")
			if len(parts) != 2 {
				invalid++
				logger.Warn("Invalid line: expected one space", "spaces", len(parts)-1, "line", line)
				continue
			}

			mod, _, _ := strings.Cut(parts[0], "@")
			dep, _, _ := strings.Cut(parts[1], "@")
			if !isSafeModPath(mod) || !isSafeModPath(dep) {
				invalid++
				logger.Warn("Invalid module path", "mod", mod, "dep", dep)
				continue
			}
			if !yield(mod, dep) {
				return
			}
		}
		if err := scanner.Err(); err != nil {
			if scanErr != nil {
				*scanErr = err
			}
			return
		}
		if verbose {
			logger.Info("Scanned lines", "total", total, "invalid", invalid)
		}
	}
}

type state struct {
	deps   map[string][]string            // [path][]path
	depSet map[string]map[string]struct{} // [path][path]
	seen   map[string]struct{}            // [path]
	repos  map[string][]string            // [repo][]path
}

func newState() *state {
	return &state{
		deps:   make(map[string][]string),
		depSet: make(map[string]map[string]struct{}),
		seen:   make(map[string]struct{}),
		repos:  make(map[string][]string),
	}
}

func (s *state) add(mod, dep string) {
	s.sawMod(mod)
	s.sawMod(dep)
	set, ok := s.depSet[mod]
	if !ok {
		set = make(map[string]struct{})
		s.depSet[mod] = set
	}
	if _, exists := set[dep]; !exists {
		set[dep] = struct{}{}
		s.deps[mod] = append(s.deps[mod], dep)
	}
}

func (s *state) sawMod(path string) {
	if _, ok := s.seen[path]; !ok {
		s.seen[path] = struct{}{}

		repo, _, _ := strings.Cut(path, "/")
		if _, ok = s.repos[repo]; !ok {
			s.repos[repo] = []string{path}
		} else {
			s.repos[repo] = append(s.repos[repo], path)
		}
	}
}

// findCycles returns cycles between deps
// deploy@v2.0.0 -> common@v2.0.0
// common@v2.0.0 -> deploy@v0.5.0
// deploy@v0.5.0 -> common@v1.0.0
//
// back-edge DFS algorithm
// edge (u, v), v is visited and an ancestor of u = we have a cycle
//
// Caveat: reports one cycle per back-edge, not every simple cycle. A cycle is
// hidden when its target has already been visited and popped via another path.
// Example: edges {a->b, a->c, b->c, c->a} — DFS at a descends a->b->c, sees
// c->a as a back-edge and reports [a,b,c]. The direct a->c->a cycle is missed
// because c is no longer on the stack when the loop at a reaches it. Fixing
// the reported cycle and re-running surfaces the hidden one, eventually, we'll find
// all the cycles.
// // Alternatively, Tarjan algorithm can be used to detect all the cycles in one run
// but it's slightly more complex to understand.
func (s *state) findCycles() [][]string {
	var cycles [][]string
	visited := make(map[string]struct{})
	// current stack of paths, ex.: a@v2.0 -> b@v1.0 -> c@v0.5
	stack := make([]string, 0)
	// positions on stack of paths, ex: {a:0, b:1, c:2}
	onStack := make(map[string]int)

	var dfs func(string)
	dfs = func(n string) {
		visited[n] = struct{}{}
		stack = append(stack, n)
		onStack[n] = len(stack) - 1

		children := slices.Clone(s.deps[n])
		slices.Sort(children)
		for _, d := range children {
			if _, ok := visited[d]; !ok {
				dfs(d)
			} else if idx, ok := onStack[d]; ok {
				// cycle detected, clone [first_ancenstor:current] which has back-edge
				cycles = append(cycles, slices.Clone(stack[idx:]))
			}
		}

		delete(onStack, n)
		stack = stack[:len(stack)-1]
	}

	deps := slices.Sorted(maps.Keys(s.deps))
	for _, dep := range deps {
		if _, ok := visited[dep]; !ok {
			dfs(dep)
		}
	}
	// append the ancestor for printing, ex.: a->b->c->a
	for ci := range cycles {
		cycles[ci] = append(cycles[ci], cycles[ci][0])
	}
	return cycles
}

func (s *state) transitiveReduction(logger *slog.Logger, verbose bool) {
	noPath := make(map[string]map[string]struct{}) // [path][path]

	// Iterate modules in a stable order
	mods := slices.Sorted(maps.Keys(s.deps))
	for _, m := range mods {
		slices.Sort(s.deps[m])
		for i := 0; i < len(s.deps[m]); {
			d := s.deps[m][i]
			// BFS for indirect paths to d, tracking nodes we touch along the way.
			// Build children from the live slice excluding index i so prior deletions are respected.
			children := make([]string, 0, len(s.deps[m])-1)
			children = append(children, s.deps[m][:i]...)
			children = append(children, s.deps[m][i+1:]...)

			var touched []string
			visited := make(map[string]struct{})
			hitSource := false
			found := false
			for len(children) > 0 && !found {
				var next []string
				for _, child := range children {
					// Check target before source so redundant self-loops (m -> ... -> m) are removed.
					if child == d {
						found = true
						break
					}
					// Block paths like m -> ... -> m -> d from counting as indirect, and record
					// that m constrained this search so we don't poison noPath.
					if child == m {
						hitSource = true
						continue
					}
					if _, ok := visited[child]; ok {
						continue
					}
					visited[child] = struct{}{}
					touched = append(touched, child)

					if none, ok := noPath[child]; ok {
						if _, ok2 := none[d]; ok2 {
							if verbose {
								logger.Info("Skipping known disconnected nodes", "mod", child, "dep", d)
							}
							continue // known not to lead to d
						}
					}
					next = append(next, s.deps[child]...)
				}
				children = next
			}

			if found {
				if verbose {
					logger.Info("Excluding transitive edge", "mod", m, "dep", d)
				}
				s.deps[m] = slices.Delete(s.deps[m], i, i+1)
				continue
			}

			// Only cache negative reachability when m did not block any path.
			if !hitSource {
				for _, t := range touched {
					none, ok := noPath[t]
					if !ok {
						none = make(map[string]struct{})
						noPath[t] = none
					}
					none[d] = struct{}{}
				}
			}
			i++
		}
	}
}

func (s *state) depsSorted() iter.Seq2[string, []string] {
	return func(yield func(string, []string) bool) {
		keys := slices.Collect(maps.Keys(s.seen))
		slices.Sort(keys)
		for _, m := range keys {
			if !yield(m, s.deps[m]) {
				return
			}
		}
	}
}

func (s *state) reposSorted() iter.Seq2[string, []string] {
	return func(yield func(string, []string) bool) {
		keys := slices.Collect(maps.Keys(s.repos))
		slices.Sort(keys)
		for _, repo := range keys {
			if !yield(repo, s.repos[repo]) {
				return
			}
		}
	}
}
