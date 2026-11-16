package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"github.com/Wali05/recoverylab/internal/audit"
	"github.com/Wali05/recoverylab/internal/config"
	"github.com/Wali05/recoverylab/internal/engine"
	"github.com/Wali05/recoverylab/internal/fixture"
)

// Release builds set this from the Git tag with -ldflags.
var version = "dev"

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	if len(args) == 0 {
		usage()
		return 2
	}
	switch args[0] {
	case "help", "--help", "-h":
		usage()
		return 0
	case "version", "--version":
		fmt.Println("RecoveryLab", currentVersion())
		return 0
	case "run":
		return runFile(args[1:])
	case "init":
		return initScenario(args[1:])
	case "discover":
		return discover(args[1:])
	case "audit":
		return runAudit(args[1:])
	case "validate":
		return validate(args[1:])
	case "demo":
		return demo(args[1:])
	case "fixture":
		return serveFixture(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", args[0])
		usage()
		return 2
	}
}

func currentVersion() string {
	if version != "dev" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return strings.TrimPrefix(info.Main.Version, "v")
	}
	return version
}

func usage() {
	fmt.Println(`RecoveryLab — find duplicate and lost writes in a local HTTP API

Usage:
  recoverylab demo                      See every check catch a deliberate bug
  recoverylab discover --base URL       Write a scenario per endpoint from an OpenAPI document
  recoverylab init --url URL --state URL  Write a scenario for one endpoint
  recoverylab audit SCENARIO.json|DIR   Run every failure that applies and explain the findings
  recoverylab run SCENARIO.json         Run only the failure named in the file
  recoverylab validate SCENARIO.json    Check a scenario without sending anything
  recoverylab fixture --mode MODE       Start the built-in test server
  recoverylab version

Failures:
  lost-response          The reply vanishes and the client retries.
  client-timeout         The client hangs up mid-request, then retries.
  concurrent-duplicates  2-64 copies of the request arrive at once.
  key-reuse              The same key comes back with a different body.
  crash-after-ack        The process is killed after a 2xx, restarted, and retried.

Reports (audit and run):
  --html FILE.html       Self-contained report with the full timeline
  --junit FILE.xml       For a CI test tab
  --markdown FILE.md     For a pull request comment or job summary
  --badge FILE.svg       For a README
  --format json          Machine-readable result on stdout; --output FILE saves it

Exit codes: 0 every check held, 1 a check found a violation, 2 a check couldn't finish.

Run "recoverylab COMMAND --help" for a command's flags.
Docs: https://github.com/Wali05/recoverylab`)
}

func validate(args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: recoverylab validate SCENARIO.json")
		return 2
	}
	c, err := config.Load(args[0])
	if err != nil {
		fmt.Fprintln(os.Stderr, "invalid scenario:", err)
		return 2
	}
	fmt.Printf("Valid: %s (%s)\n", c.Name, c.Scenario)
	return 0
}

func runFile(args []string) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	format := fs.String("format", "text", "text or json")
	output := fs.String("output", "", "write JSON report to a file")
	repeat := fs.Int("repeat", 1, "run the scenario 1-100 times with fresh run IDs")
	junit := fs.String("junit", "", "write a JUnit XML report for CI")
	html := fs.String("html", "", "write a self-contained HTML report")
	markdown := fs.String("markdown", "", "write a Markdown summary, such as $GITHUB_STEP_SUMMARY")
	badge := fs.String("badge", "", "write an SVG badge for a README")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: recoverylab run [flags] SCENARIO.json")
		return 2
	}
	if *format != "text" && *format != "json" {
		fmt.Fprintln(os.Stderr, "--format must be text or json")
		return 2
	}
	if *repeat < 1 || *repeat > 100 {
		fmt.Fprintln(os.Stderr, "--repeat must be between 1 and 100")
		return 2
	}
	c, err := config.Load(fs.Arg(0))
	if err != nil {
		fmt.Fprintln(os.Stderr, "invalid scenario:", err)
		return 2
	}
	reports := make([]engine.Report, 0, *repeat)
	for i := 0; i < *repeat; i++ {
		reports = append(reports, engine.Run(context.Background(), c))
	}
	batch := summarize(reports)
	var payload any = reports[0]
	if *repeat > 1 {
		payload = batch
	}
	encoded, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		fmt.Fprintln(os.Stderr, "encode report:", err)
		return 2
	}
	if *output != "" {
		if err := os.WriteFile(*output, append(encoded, '\n'), 0644); err != nil {
			fmt.Fprintln(os.Stderr, "write report:", err)
			return 2
		}
	}
	if err := writeReports([]audit.Report{audit.FromRuns(c, reports)}, reportPaths{*junit, *html, *markdown, *badge}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if *format == "json" {
		fmt.Println(string(encoded))
	} else if *repeat > 1 {
		printBatch(os.Stdout, newStyle(os.Stdout), batch)
	} else {
		printReport(os.Stdout, newStyle(os.Stdout), reports[0])
	}
	switch batch.Status {
	case "PASS":
		return 0
	case "VIOLATION":
		return 1
	default:
		return 2
	}
}

type BatchReport struct {
	Status     string          `json:"status"`
	Runs       int             `json:"runs"`
	Passed     int             `json:"passed"`
	Violations int             `json:"violations"`
	Errors     int             `json:"errors"`
	Reports    []engine.Report `json:"reports"`
}

func summarize(reports []engine.Report) BatchReport {
	b := BatchReport{Status: "PASS", Runs: len(reports), Reports: reports}
	for _, r := range reports {
		switch r.Status {
		case "PASS":
			b.Passed++
		case "VIOLATION":
			b.Violations++
		default:
			b.Errors++
		}
	}
	if b.Violations > 0 {
		b.Status = "VIOLATION"
	} else if b.Errors > 0 {
		b.Status = "ERROR"
	}
	return b
}

func freeAddress() (string, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr, nil
}

func demo(args []string) int {
	if len(args) != 0 {
		fmt.Fprintln(os.Stderr, "usage: recoverylab demo")
		return 2
	}
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	root, err := os.MkdirTemp("", "recoverylab-demo-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	defer os.RemoveAll(root)
	cases := []struct{ label, good, bad, scenario string }{
		{"Reply lost, client retries", "correct", "duplicate-bug", config.LostResponse},
		{"Client hangs up mid-request", "correct", "abort-bug", config.ClientTimeout},
		{"16 requests at once", "correct", "race-bug", config.ConcurrentDuplicates},
		{"Same key, different body", "correct", "duplicate-bug", config.KeyReuse},
		{"Crash right after 2xx", "correct", "early-ack-bug", config.CrashAfterAck},
	}
	s := newStyle(os.Stdout)
	fmt.Fprintf(os.Stdout, "\n %s %s\n\n", s.bold("RecoveryLab demo"), s.dim("· each failure against a correct server and one with a deliberate bug"))
	fmt.Fprintf(os.Stdout, "  %-29s %-17s %s\n", "", s.dim(fmt.Sprintf("%-17s", "correct server")), s.dim("buggy server"))
	allGood, n := true, 0
	for _, item := range cases {
		var cells []string
		for _, side := range []struct{ mode, want string }{{item.good, "PASS"}, {item.bad, "VIOLATION"}} {
			addr, err := freeAddress()
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 2
			}
			base := "http://" + addr
			delta := int64(1)
			c := config.Config{
				Name: side.mode + "/" + item.scenario, Scenario: item.scenario, Timeout: "15s",
				Service: &config.Service{Command: []string{exe, "fixture", "--listen", addr, "--mode", side.mode, "--journal", filepath.Join(root, fmt.Sprintf("case-%d", n), "journal.jsonl")}, ReadyURL: base + "/health", StartupTimeout: "5s"},
				Request: config.Request{Method: "POST", URL: base + "/operations", Headers: map[string]string{"Idempotency-Key": "recoverylab-{{run_id}}"}, Body: json.RawMessage(`{"amount":1}`)},
				Observe: config.Observation{URL: base + "/state", Pointer: "/count", ExpectedDelta: &delta},
			}
			n++
			switch item.scenario {
			case config.ConcurrentDuplicates:
				c.Concurrency = 16
			case config.KeyReuse:
				c.ChangedBody = json.RawMessage(`{"amount":2}`)
			}
			r := engine.Run(context.Background(), c)
			if r.Status != side.want {
				allGood = false
				fmt.Fprintf(os.Stderr, "%s: got %s, expected %s\n", r.Name, r.Status, side.want)
				if r.Error != "" {
					fmt.Fprintln(os.Stderr, "  ", r.Error)
				}
			}
			cells = append(cells, demoResult(s, r))
		}
		fmt.Fprintf(os.Stdout, "  %-29s %s %s\n", item.label, cells[0], cells[1])
	}
	fmt.Fprintf(os.Stdout, "\n  %s\n\n", s.dim("writes observed / writes expected, with the name of the bug"))
	if !allGood {
		fmt.Fprintln(os.Stderr, "Demo failed: at least one fixture missed its expected outcome.")
		return 1
	}
	fmt.Fprintf(os.Stdout, " %s\n", s.bold(fmt.Sprintf("Demo passed: %d correct cases held; %d injected bugs were caught.", len(cases), len(cases))))
	fmt.Fprintln(os.Stdout, "\n Try it on your own API (start it first):")
	fmt.Fprintln(os.Stdout, "   recoverylab init --url http://127.0.0.1:8080/orders \\")
	fmt.Fprintln(os.Stdout, "     --state http://127.0.0.1:8080/orders --body '{\"sku\":\"book\"}'")
	fmt.Fprintln(os.Stdout, "   recoverylab audit recoverylab.json")
	fmt.Fprintln(os.Stdout)
	return 0
}

// demoResult is one cell of the demo table, padded before coloring so the
// columns line up: "PASS 1/1" or "VIOLATION 2/1  abort-bug".
func demoResult(s style, r engine.Report) string {
	text := r.Status
	if r.Observed != nil && r.Expected != nil {
		text = fmt.Sprintf("%s %d/%d", r.Status, *r.Observed-*r.Baseline, *r.Expected-*r.Baseline)
	}
	mode, _, _ := strings.Cut(r.Name, "/")
	if r.Status == "PASS" {
		return s.green(fmt.Sprintf("%-17s", text))
	}
	return s.red(fmt.Sprintf("%-15s", text)) + " " + s.dim(mode)
}

func serveFixture(args []string) int {
	fs := flag.NewFlagSet("fixture", flag.ContinueOnError)
	listen := fs.String("listen", "127.0.0.1:8080", "listen address")
	mode := fs.String("mode", "correct", strings.Join(fixture.Modes, ", "))
	journal := fs.String("journal", "journal.jsonl", "persistent journal path")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		return 2
	}
	host, _, err := net.SplitHostPort(*listen)
	ip := net.ParseIP(host)
	if err != nil || (!strings.EqualFold(host, "localhost") && (ip == nil || !ip.IsLoopback())) {
		fmt.Fprintln(os.Stderr, "fixture --listen must use a loopback address such as 127.0.0.1:8080")
		return 2
	}
	handler, err := fixture.New(*mode, *journal)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	server := &http.Server{Addr: *listen, Handler: handler, ReadHeaderTimeout: 3 * time.Second}
	if err := server.ListenAndServe(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	return 0
}
