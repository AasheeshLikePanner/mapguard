package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"mapguard/internal/contract"
	"mapguard/internal/replay"
	"mapguard/internal/snapshot"
)

const (
	exitPass        = 0
	exitBlocking    = 1
	exitOperational = 2
	exitInterrupted = 130
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return exitOperational
	}
	switch args[0] {
	case "capture":
		return runCapture(ctx, args[1:], stdout, stderr)
	case "check":
		return runCheck(ctx, args[1:], stdout, stderr)
	case "impact":
		return runImpact(ctx, args[1:], stdout, stderr)
	case "audit":
		return runAudit(ctx, args[1:], stdout, stderr)
	case "replay":
		return runReplay(ctx, args[1:], stdout, stderr)
	case "help", "-h", "--help":
		usage(stdout)
		return exitPass
	default:
		fmt.Fprintf(stderr, "mapguard: unknown command %q\n", args[0])
		usage(stderr)
		return exitOperational
	}
}

type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }

func (s *stringList) Set(value string) error {
	*s = append(*s, value)
	return nil
}

func runCapture(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("capture", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var maps stringList
	fs.Var(&maps, "map", "map key to capture (repeatable)")
	out := fs.String("out", "", "output snapshot directory")
	importPath := fs.String("import", "", "publish a saved capture index instead of using the network")
	scan := fs.Bool("scan", false, "walk the public catalogue (requires --max-maps and --deadline)")
	limit := fs.Int("limit", snapshot.DefaultLimit, "catalogue page size, 1..100")
	maxMaps := fs.Int("max-maps", 0, "map budget for --scan")
	maxPages := fs.Int("max-pages", snapshot.DefaultMaxPages, "page budget for --scan")
	maxRequests := fs.Int("max-requests", snapshot.DefaultMaxRequests, "total request budget")
	deadline := fs.Duration("deadline", snapshot.DefaultDeadline, "capture deadline")
	protocols := fs.Bool("protocols", false, "also capture the OpenAPI document and the MCP manifest")
	confirm := fs.Bool("confirm-removals", false, "re-GET a 404 after --removal-wait to confirm absence")
	removalWait := fs.Duration("removal-wait", 60*time.Second, "wait between a 404 and its confirmation")
	if err := fs.Parse(args); err != nil {
		return exitOperational
	}
	if *out == "" {
		fmt.Fprintln(stderr, "mapguard capture: --out is required")
		return exitOperational
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "mapguard capture: unexpected argument %q\n", fs.Arg(0))
		return exitOperational
	}

	var src snapshot.Source
	if *importPath != "" {
		if *scan {
			fmt.Fprintln(stderr, "mapguard capture: --scan is a live catalogue read and cannot be combined with --import")
			return exitOperational
		}
		local, err := snapshot.NewLocalSource(*importPath)
		if err != nil {
			fmt.Fprintf(stderr, "mapguard capture: %v\n", err)
			return exitOperational
		}
		src = local
	} else {
		src = snapshot.NewHTTPSource()
	}

	plan := snapshot.Plan{
		Maps:           maps,
		Scan:           *scan,
		Limit:          *limit,
		MaxMaps:        *maxMaps,
		MaxPages:       *maxPages,
		MaxRequests:    *maxRequests,
		Deadline:       *deadline,
		Protocols:      *protocols,
		ConfirmRemoval: *confirm,
		RemovalWait:    *removalWait,
	}
	manifest, err := snapshot.Capture(ctx, src, plan, *out)
	if err != nil {
		fmt.Fprintf(stderr, "mapguard capture: %v\n", err)
		return exitOperational
	}

	var observed, confirmed, unconfirmed, missing int
	for _, m := range manifest.Coverage.Maps {
		switch m.Status {
		case snapshot.MapObserved:
			observed++
		case snapshot.MapAbsentConfirmed:
			confirmed++
		case snapshot.MapAbsentUnconfirmed:
			unconfirmed++
		default:
			missing++
		}
	}
	text := fmt.Sprintf("snapshot: %s\ncapture:  %s\nsource:   %s\nmaps:     %d observed, %d confirmed absent, %d unconfirmed, %d missing\nobservations: %d\ncoverage: %s",
		*out, manifest.CaptureID, originLabel(manifest.Origin, manifest.SourceMode),
		observed, confirmed, unconfirmed, missing, len(manifest.Observations), manifest.Coverage.Status)
	if manifest.Coverage.Reason != "" {
		text += "\nreason:   " + manifest.Coverage.Reason
	}
	if _, err := io.WriteString(stdout, text+"\n"); err != nil {
		fmt.Fprintf(stderr, "mapguard capture: write output: %v\n", err)
		return exitOperational
	}
	if ctx.Err() != nil {
		return exitInterrupted
	}
	if manifest.Coverage.Status != snapshot.CoverageComplete {
		return exitOperational
	}
	return exitPass
}

func runCheck(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	base := fs.String("base", "", "baseline snapshot directory")
	candidate := fs.String("candidate", "", "candidate snapshot directory")
	format := fs.String("format", "text", "output format: text or json")
	strict := fs.Bool("strict", false, "treat REVIEW findings as blocking")
	index := fs.String("index", "", "directory for a persistent index of validated contracts (speeds up repeat runs)")
	required := stringList{}
	fs.Var(&required, "require-map", "map key that must be conclusive (repeatable)")
	if err := fs.Parse(args); err != nil {
		return exitOperational
	}
	if *base == "" || *candidate == "" {
		fmt.Fprintln(stderr, "mapguard check: --base and --candidate are required")
		return exitOperational
	}
	if err := validFormat(*format); err != nil {
		fmt.Fprintf(stderr, "mapguard check: %v\n", err)
		return exitOperational
	}
	before, err := snapshot.Load(*base)
	if err != nil {
		fmt.Fprintf(stderr, "mapguard check: %v\n", err)
		return exitOperational
	}
	after, err := snapshot.Load(*candidate)
	if err != nil {
		fmt.Fprintf(stderr, "mapguard check: %v\n", err)
		return exitOperational
	}

	cache := contract.NewCache()
	if *index != "" {
		cache, err = contract.OpenCache(*index)
		if err != nil {
			fmt.Fprintf(stderr, "mapguard check: %v\n", err)
			return exitOperational
		}
	}
	report := cache.Check(before, after, contract.Policy{RequireMaps: required})
	if err := cache.Close(); err != nil {
		fmt.Fprintf(stderr, "mapguard check: index not saved: %v\n", err)
	}
	code := exitForReport(ctx, report, *strict)
	if err := writeContractReport(stdout, report, *format, code); err != nil {
		fmt.Fprintf(stderr, "mapguard check: write output: %v\n", err)
		return exitOperational
	}
	return code
}

func runImpact(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("impact", flag.ContinueOnError)
	fs.SetOutput(stderr)
	base := fs.String("base", "", "baseline snapshot directory")
	candidate := fs.String("candidate", "", "candidate snapshot directory")
	consumersPath := fs.String("consumers", "", "consumer manifest describing known workflow calls")
	format := fs.String("format", "text", "output format: text or json")
	strict := fs.Bool("strict", false, "treat calls needing review as blocking")
	index := fs.String("index", "", "directory for a persistent index of validated contracts")
	required := stringList{}
	fs.Var(&required, "require-map", "map key that must be conclusive (repeatable)")
	if err := fs.Parse(args); err != nil {
		return exitOperational
	}
	if *base == "" || *candidate == "" || *consumersPath == "" {
		fmt.Fprintln(stderr, "mapguard impact: --base, --candidate and --consumers are required")
		return exitOperational
	}
	if err := validFormat(*format); err != nil {
		fmt.Fprintf(stderr, "mapguard impact: %v\n", err)
		return exitOperational
	}
	consumers, err := contract.LoadConsumers(*consumersPath)
	if err != nil {
		fmt.Fprintf(stderr, "mapguard impact: %v\n", err)
		return exitOperational
	}
	before, err := snapshot.Load(*base)
	if err != nil {
		fmt.Fprintf(stderr, "mapguard impact: %v\n", err)
		return exitOperational
	}
	after, err := snapshot.Load(*candidate)
	if err != nil {
		fmt.Fprintf(stderr, "mapguard impact: %v\n", err)
		return exitOperational
	}

	cache := contract.NewCache()
	if *index != "" {
		cache, err = contract.OpenCache(*index)
		if err != nil {
			fmt.Fprintf(stderr, "mapguard impact: %v\n", err)
			return exitOperational
		}
	}
	report := cache.Impact(before, after, contract.Policy{RequireMaps: required}, consumers)
	if err := cache.Close(); err != nil {
		fmt.Fprintf(stderr, "mapguard impact: index not saved: %v\n", err)
	}
	code := exitForImpact(ctx, report, *strict)
	if err := writeImpactReport(stdout, report, *format, code); err != nil {
		fmt.Fprintf(stderr, "mapguard impact: write output: %v\n", err)
		return exitOperational
	}
	return code
}

func exitForImpact(ctx context.Context, report contract.ImpactReport, strict bool) int {
	if ctx.Err() != nil {
		return exitInterrupted
	}
	if report.Unknown() {
		return exitOperational
	}
	if report.Blocking(strict) {
		return exitBlocking
	}
	return exitPass
}

// maxImpactLines bounds the human-readable call listing. The JSON form carries
// every call; the text form is for a person reading a terminal.
const maxImpactLines = 24

type jsonImpactReport struct {
	FormatVersion int `json:"format_version"`
	contract.ImpactReport
	Exit int `json:"exit"`
}

func writeImpactReport(w io.Writer, report contract.ImpactReport, format string, code int) error {
	if format == "json" {
		blob, err := json.MarshalIndent(jsonImpactReport{FormatVersion: 1, ImpactReport: report, Exit: code}, "", "  ")
		if err != nil {
			return err
		}
		_, err = w.Write(append(blob, '\n'))
		return err
	}
	_, err := io.WriteString(w, renderImpactReport(report, code))
	return err
}

func renderImpactReport(report contract.ImpactReport, code int) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "mapguard impact\n")
	fmt.Fprintf(&sb, "base:      %s (capture %s)\n", report.Base, report.BaseCapture)
	fmt.Fprintf(&sb, "candidate: %s (capture %s)\n", report.Candidate, report.CandidateCapture)
	fmt.Fprintf(&sb, "consumers: %d workflow(s), %d call(s)\n\n", report.Workflows, report.Calls)

	c := report.Counts
	for _, row := range []struct {
		label string
		n     int
	}{
		{"incompatible", c.Incompatible},
		{"needs review", c.Review},
		{"compatible", c.Compatible},
		{"unaffected", c.Unaffected},
		{"unknown", c.Unknown},
	} {
		fmt.Fprintf(&sb, "%-14s %d\n", row.label, row.n)
	}

	shown := report.Impacts
	truncated := 0
	if len(shown) > maxImpactLines {
		truncated = len(shown) - maxImpactLines
		shown = shown[:maxImpactLines]
	}
	sb.WriteString("\n")
	lastClass := contract.ImpactClass("")
	for _, impact := range shown {
		if impact.Class != lastClass {
			fmt.Fprintf(&sb, "%s\n", strings.ToUpper(string(impact.Class)))
			lastClass = impact.Class
		}
		fmt.Fprintf(&sb, "  %s call %d  %s %s\n", impact.Workflow, impact.Ordinal, impact.MapKey, impact.Action)
		for _, reason := range impact.Reasons {
			fmt.Fprintf(&sb, "    %s  %s\n", reason.RuleID, reason.Detail)
			if reason.Witness != "" {
				fmt.Fprintf(&sb, "    witness: %s\n", reason.Witness)
			}
		}
	}
	if truncated > 0 {
		fmt.Fprintf(&sb, "  ... %d more call(s); use --format json for all of them\n", truncated)
	}
	if len(shown) == 0 {
		sb.WriteString("no consumer call is affected by the checked changes\n")
	}
	for _, note := range report.Notes {
		fmt.Fprintf(&sb, "\nnote: %s\n", note)
	}
	fmt.Fprintf(&sb, "\nexit: %d\n", code)
	return sb.String()
}

func runAudit(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("audit", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("snapshot", "", "snapshot directory to audit")
	format := fs.String("format", "text", "output format: text or json")
	strict := fs.Bool("strict", false, "treat REVIEW findings as blocking")
	if err := fs.Parse(args); err != nil {
		return exitOperational
	}
	if *dir == "" {
		fmt.Fprintln(stderr, "mapguard audit: --snapshot is required")
		return exitOperational
	}
	if err := validFormat(*format); err != nil {
		fmt.Fprintf(stderr, "mapguard audit: %v\n", err)
		return exitOperational
	}
	snap, err := snapshot.Load(*dir)
	if err != nil {
		fmt.Fprintf(stderr, "mapguard audit: %v\n", err)
		return exitOperational
	}
	report := contract.Audit(snap)
	code := exitForReport(ctx, report, *strict)
	if err := writeContractReport(stdout, report, *format, code); err != nil {
		fmt.Fprintf(stderr, "mapguard audit: write output: %v\n", err)
		return exitOperational
	}
	return code
}

func runReplay(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("replay", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cases := fs.String("cases", "", "replay case file")
	format := fs.String("format", "text", "output format: text or json")
	strict := fs.Bool("strict", false, "treat REVIEW findings as blocking")
	if err := fs.Parse(args); err != nil {
		return exitOperational
	}
	if *cases == "" {
		fmt.Fprintln(stderr, "mapguard replay: --cases is required")
		return exitOperational
	}
	if err := validFormat(*format); err != nil {
		fmt.Fprintf(stderr, "mapguard replay: %v\n", err)
		return exitOperational
	}
	list, err := replay.LoadFile(*cases)
	if err != nil {
		fmt.Fprintf(stderr, "mapguard replay: %v\n", err)
		return exitOperational
	}
	report := replay.CheckCases(list)
	code := exitForReplay(ctx, report, *strict)
	if err := writeReplayReport(stdout, report, *format, code); err != nil {
		fmt.Fprintf(stderr, "mapguard replay: write output: %v\n", err)
		return exitOperational
	}
	return code
}

func exitForReport(ctx context.Context, report contract.Report, strict bool) int {
	if ctx.Err() != nil {
		return exitInterrupted
	}
	if report.Coverage.Unknown {
		return exitOperational
	}
	if report.Blocking(strict) {
		return exitBlocking
	}
	return exitPass
}

func exitForReplay(ctx context.Context, report replay.Report, strict bool) int {
	if ctx.Err() != nil {
		return exitInterrupted
	}
	if report.Unknown {
		return exitOperational
	}
	if report.Blocking() {
		return exitBlocking
	}
	if strict {
		for _, finding := range report.Findings {
			if finding.Severity == contract.Review {
				return exitBlocking
			}
		}
	}
	return exitPass
}

func validFormat(format string) error {
	switch format {
	case "text", "json":
		return nil
	}
	return fmt.Errorf("unknown --format %q (want text or json)", format)
}

type jsonContractReport struct {
	FormatVersion int `json:"format_version"`
	contract.Report
	Exit int `json:"exit"`
}

func writeContractReport(w io.Writer, report contract.Report, format string, code int) error {
	if format == "json" {
		blob, err := json.MarshalIndent(jsonContractReport{FormatVersion: 1, Report: report, Exit: code}, "", "  ")
		if err != nil {
			return err
		}
		_, err = w.Write(append(blob, '\n'))
		return err
	}
	_, err := io.WriteString(w, renderContractReport(report, code))
	return err
}

func renderContractReport(report contract.Report, code int) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "mapguard %s\n", report.Command)
	if report.Command == "audit" {
		fmt.Fprintf(&sb, "snapshot:  %s (capture %s, %s)\n", report.Base, report.BaseCapture, report.BaseStatus)
	} else {
		fmt.Fprintf(&sb, "base:      %s (capture %s, %s)\n", report.Base, report.BaseCapture, report.BaseStatus)
		fmt.Fprintf(&sb, "candidate: %s (capture %s, %s)\n", report.Candidate, report.CandidateCapture, report.CandidateStatus)
	}
	if report.Origin != "" {
		fmt.Fprintf(&sb, "source:    %s\n", originLabel(report.Origin, report.SourceMode))
	}
	sb.WriteString("\n")
	if len(report.Findings) == 0 {
		sb.WriteString("no findings\n")
	}
	for _, finding := range report.Findings {
		renderFinding(&sb, finding)
	}
	sb.WriteString("\n")
	fmt.Fprintf(&sb, "coverage: %d of %d base maps comparable\n", report.Coverage.MapsCompared, report.Coverage.BaseMaps)
	if len(report.Coverage.Inconclusive) > 0 {
		fmt.Fprintf(&sb, "unknown:  %s\n", strings.Join(report.Coverage.Inconclusive, ", "))
	}
	for _, note := range report.Coverage.Notes {
		fmt.Fprintf(&sb, "note:     %s\n", note)
	}
	counts := map[contract.Severity]int{}
	for _, finding := range report.Findings {
		counts[finding.Severity]++
	}
	fmt.Fprintf(&sb, "findings: %d breaking, %d review, %d info, %d unknown\n",
		counts[contract.Breaking], counts[contract.Review], counts[contract.Info], counts[contract.Unknown])
	fmt.Fprintf(&sb, "exit: %d\n", code)
	return sb.String()
}

func renderFinding(sb *strings.Builder, finding contract.Finding) {
	identity := finding.MapKey
	if finding.Action != "" {
		identity += " " + finding.Action
	}
	if finding.Param != "" {
		identity += " " + finding.Param
	}
	line := fmt.Sprintf("%-8s %-34s %s", finding.Severity, finding.RuleID, identity)
	fmt.Fprintf(sb, "%s\n", strings.TrimRight(line, " "))
	if finding.Before != nil {
		fmt.Fprintf(sb, "  before: %s\n", renderSnippet(finding.Before))
	}
	if finding.After != nil {
		fmt.Fprintf(sb, "  after:  %s\n", renderSnippet(finding.After))
	}
	if finding.Witness != "" {
		fmt.Fprintf(sb, "  witness: %s\n", finding.Witness)
	}
	fmt.Fprintf(sb, "  why:    %s\n", finding.Explanation)
}

func renderSnippet(snippet *contract.Snippet) string {
	text := snippet.JSON
	if snippet.Pointer != "" {
		text += "  @" + snippet.Pointer
	}
	if snippet.SHA256 != "" {
		digest := snippet.SHA256
		if len(digest) > 8 {
			digest = digest[:8]
		}
		text += "  sha256:" + digest
	}
	return text
}

type jsonReplayReport struct {
	FormatVersion int `json:"format_version"`
	replay.Report
	Exit int `json:"exit"`
}

func writeReplayReport(w io.Writer, report replay.Report, format string, code int) error {
	if format == "json" {
		blob, err := json.MarshalIndent(jsonReplayReport{FormatVersion: 1, Report: report, Exit: code}, "", "  ")
		if err != nil {
			return err
		}
		_, err = w.Write(append(blob, '\n'))
		return err
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "mapguard replay\ncases: %d passed, %d failed\n\n", report.Passed, report.Failed)
	for _, result := range report.Cases {
		status := "PASS"
		if !result.Pass {
			status = "FAIL"
		}
		fmt.Fprintf(&sb, "%s %s %s/%s expected %s, observed %s\n", status, result.ID, result.Protocol, result.Origin, result.Expected, result.Observed)
		if result.Reason != "" {
			fmt.Fprintf(&sb, "  why: %s\n", result.Reason)
		}
	}
	if len(report.Findings) > 0 {
		sb.WriteString("\n")
		for _, finding := range report.Findings {
			renderFinding(&sb, finding)
		}
	}
	fmt.Fprintf(&sb, "\nexit: %d\n", code)
	_, err := io.WriteString(w, sb.String())
	return err
}

func originLabel(origin, mode string) string {
	switch origin {
	case "synthetic":
		return "SYNTHETIC MUTATION (derived from documented shape)"
	case "live", "":
		if mode == snapshot.ModeImport {
			return "IMPORTED PUBLIC METADATA"
		}
		return "LIVE PUBLIC METADATA"
	default:
		return strings.ToUpper(origin)
	}
}

func usage(w io.Writer) {
	fmt.Fprint(w, `mapguard - external consumer compatibility gate for AgentWeb Action Maps

usage:
  mapguard capture --map <key> [--map <key>...] --out <dir>
  mapguard capture --import <index.json> --out <dir>
  mapguard audit   --snapshot <dir> [--format text|json] [--strict]
  mapguard check   --base <dir> --candidate <dir> [--format text|json] [--strict]
  mapguard impact  --base <dir> --candidate <dir> --consumers <file.json>
                   [--format text|json] [--strict]
  mapguard replay  --cases <file.json> [--format text|json] [--strict]

capture reads public metadata only: GET /api/sites and /api/sites/{map_key}.
It never calls an execution endpoint, never needs an API key and never writes
to a third-party site. --scan needs explicit --max-maps and --deadline budgets.

exit codes:
  0   pass
  1   conclusive blocking finding, or a replay assertion failure
  2   invalid input, operational failure, required UNKNOWN or incomplete evidence
  130 interrupted
`)
}
