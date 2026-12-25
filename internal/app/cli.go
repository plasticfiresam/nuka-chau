// Package app coordinates command-line analysis, saved plans and live sessions.
package app

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	"github.com/plasticfiresam/nuka-chau/internal/impact"
)

const allDepth = -1

var version = "dev"

func parseDepth(input string) (int, error) {
	if input == "all" {
		return allDepth, nil
	}
	n, err := strconv.ParseUint(input, 10, 31)
	if err != nil {
		return 0, fmt.Errorf("depth must be a non-negative integer or all")
	}
	return int(n), nil
}

func printScore(out io.Writer, f impact.File) {
	if f.Score == 0 {
		return
	}
	fmt.Fprintf(out, "  score=%d", f.Score)
	for _, c := range f.Contributors {
		fmt.Fprintf(out, "  +%d:%s/L%d", c.Points, c.Path, c.Level)
	}
}

// Run executes one CLI request or serves the interactive viewer until cancellation.
func Run(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("nuka-chau", flag.ContinueOnError)
	command := ""
	if len(args) > 0 && (args[0] == "index" || args[0] == "plan" || args[0] == "review") {
		command, args = args[0], args[1:]
	}
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), "Usage: nuka-chau [index | plan -from TARGET | review [-since snapshot|ID]] [flags]")
		flags.PrintDefaults()
	}
	showVersion := flags.Bool("version", false, "print version and exit")
	cacheDir := flags.String("cache-dir", os.Getenv("NUKA_CACHE_DIR"), "directory for private SQLite indexes (default: user cache)")
	noCache := flags.Bool("no-cache", false, "analyze without reading or writing a persistent index")
	rebuild := flags.Bool("rebuild", false, "rebuild index facts, retaining the explicit plan (index only)")
	since := flags.String("since", "", "compare with the latest plan ('snapshot') or a specific plan ID (review only)")
	root := flags.String("root", ".", "project directory")
	manifest := flags.String("workspace", "", "trusted JSON manifest of projects, adapters, frameworks and integrations")
	base := flags.String("base", "HEAD", "Git tree or revision to compare to the working tree")
	var from, names []string
	flags.Func("symbol", "unique declaration name or file#Class.method; repeat for several (plan only)", func(v string) error {
		return selector(v, &from, &names)
	})
	flags.Func("from", "relative file, file:line or file#Class.method; repeat to combine seeds instead of Git", func(v string) error {
		from = append(from, v)
		return nil
	})
	depthFlag := flags.String("depth", "3", "number of file boundaries to cross, or all for all reachable symbols")
	asContext := flags.Bool("context", false, "compact JSON for an agent: plan with -from or review Git changes")
	var q contextQuery
	flags.IntVar(&q.limit, "limit", defaultLimit, "maximum items per context section (1–50)")
	flags.StringVar(&q.focus, "focus", "", "prioritize a path or symbol substring in context")
	flags.BoolVar(&q.expand, "expand", false, "include full context chains")
	asJSON := flags.Bool("json", false, "print the directed graph and file summary as JSON")
	asGraph := flags.Bool("graph", false, "print graph nodes and edges instead of the file summary")
	ui := flags.Bool("ui", false, "watch the project and serve the live impact graph on localhost")
	port := flags.Int("port", 7331, "local UI port; 0 chooses a free port")
	config := flags.String("adapter", "", "dart, flutter, ts, php, react-native, nuxt, or a trusted LSP JSON file")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *showVersion {
		_, err := fmt.Fprintf(out, "nuka-chau %s\n", version)
		return err
	}
	set := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if command != "" && (*ui || *asGraph) || set["symbol"] && command != "plan" || *rebuild && command != "index" ||
		command == "index" && (len(from) > 0 || *asContext || set["base"] || set["depth"]) ||
		command == "review" && len(from) > 0 || set["since"] && (command != "review" || *since == "" || set["base"]) ||
		*noCache && (command == "index" || command == "plan" || *since != "") {
		return fmt.Errorf("invalid command options; see -help")
	}
	if command == "plan" && (len(from)+len(names) == 0 || set["base"]) {
		return fmt.Errorf("plan needs -from or -symbol instead of a Git base")
	}
	if (command == "plan" || command == "review") && !*asJSON {
		*asContext = true
	}
	if *asContext {
		if err := q.validate(); err != nil {
			return err
		}
	}
	depth, err := parseDepth(*depthFlag)
	if err != nil {
		return err
	}
	if flags.NArg() != 0 || (*ui && (*asJSON || *asGraph || *asContext)) || (*asGraph && (*asJSON || *asContext)) ||
		(!*asContext && (q.focus != "" || q.expand || q.limit != defaultLimit)) {
		return fmt.Errorf("invalid arguments; see -help")
	}
	plan, err := loadLayout(*root, *config, *manifest)
	if err != nil {
		return err
	}
	start := time.Now()
	if !*ui && command != "index" && depth != allDepth && *since == "" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
	}
	s := newSession(ctx, plan, *base)
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.close()
	}()
	if *ui {
		return s.serve(*port, from, depth, out)
	}
	var cache *indexCache
	if !*noCache {
		cache, err = startCache(s, *cacheDir, *rebuild)
		if err != nil {
			return err
		}
		defer cache.store.Close()
	}
	if command == "index" {
		if err := cache.warm(); err != nil {
			return err
		}
		if err := cache.commit(); err != nil {
			return err
		}
		stats := cache.stats
		stats.Elapsed = time.Since(start).Milliseconds()
		if *asJSON {
			return json.NewEncoder(out).Encode(stats)
		}
		_, err = fmt.Fprintf(out, "SQLite: %s\n%d files, %d updated, %d reused, %d removed (%d ms)\n", stats.Path, stats.Files, stats.Updated, stats.Reused, stats.Removed, stats.Elapsed)
		return err
	}
	var saved *forecast
	if *since != "" {
		saved, err = cache.loadPlan(*since)
		if err != nil {
			return err
		}
		if set["depth"] && saved.Depth != depth {
			return fmt.Errorf("review depth must match plan; omit -depth to inherit it")
		}
		depth = saved.Depth
		s.base, s.fromPlan = "snapshot", true
	}
	if len(names) > 0 {
		resolved, err := cache.resolveNames(names)
		if err != nil {
			return err
		}
		from = append(from, resolved...)
	}
	r, err := s.analyze(from, depth)
	if err != nil {
		return err
	}
	if command == "plan" {
		r.Snapshot, err = cache.savePlan(from, depth, r.Files)
		if err != nil {
			return err
		}
	} else if saved != nil {
		limit := 0
		if *asContext {
			limit = q.limit
		}
		r.Snapshot, r.Delta = saved.ID, saved.compare(r.Files, limit)
	}
	var b brief
	if *asContext {
		b = s.brief(r, from, depth, q, start)
	}
	if cache != nil {
		if err := cache.commit(); err != nil {
			return err
		}
	}
	if *asContext {
		b.Elapsed = time.Since(start).Milliseconds()
		return json.NewEncoder(out).Encode(b)
	}
	if *asJSON {
		r.Elapsed = time.Since(start).Milliseconds()
		return json.NewEncoder(out).Encode(r)
	}
	for _, warning := range r.Warnings {
		fmt.Fprintln(out, "Warning:", warning)
	}
	for _, c := range r.Changes {
		fmt.Fprintf(out, "Change: %s  %s", c.Path, c.Kind)
		if c.Reason != "" {
			fmt.Fprintf(out, " (%s)", c.Reason)
		}
		for _, e := range c.Effects {
			fmt.Fprintf(out, "  %s", e.Kind)
			if e.Symbol != "" {
				fmt.Fprintf(out, "#%s", e.Symbol)
			}
			if e.After != nil {
				fmt.Fprintf(out, ":%d", e.After.Line)
			} else if e.Before != nil {
				fmt.Fprintf(out, ":%d [%s]", e.Before.Line, s.base)
			}
		}
		if c.Truncated {
			fmt.Fprint(out, " …")
		}
		fmt.Fprintln(out)
	}
	if *asGraph {
		r.Network.Print(out)
		for _, f := range r.Files {
			if f.Score > 0 {
				fmt.Fprint(out, f.Path)
				printScore(out, f)
				fmt.Fprintln(out)
			}
		}
		return nil
	}
	if len(r.Files) == 0 {
		fmt.Fprintln(out, "No matching source changes.")
	}
	for _, f := range r.Files {
		fmt.Fprintf(out, "L%d  %s", f.Level, f.Path)
		for _, src := range f.Sources {
			fmt.Fprintf(out, "  %s:%d", src.Symbol, src.Line)
		}
		if len(f.Chain) != 0 {
			for i := len(f.Chain) - 1; i >= 0; i-- {
				p := f.Chain[i]
				if i != len(f.Chain)-1 {
					fmt.Fprint(out, " ← ", p.Path)
				}
				fmt.Fprintf(out, ":%d", p.Line)
				if p.Symbol != "" {
					fmt.Fprint(out, "#", p.Symbol)
				}
				if p.Via != "" {
					fmt.Fprint(out, " [", p.Via, "]")
				}
			}
		}
		if f.Revision != "" {
			fmt.Fprintf(out, "  [%s]", f.Revision)
		}
		printScore(out, f)
		fmt.Fprintln(out)
	}
	return nil
}
