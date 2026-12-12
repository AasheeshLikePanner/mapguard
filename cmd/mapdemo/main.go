// Command mapdemo demonstrates MapGuard end to end on a synthetic catalogue.
//
// It publishes real snapshots through the same integrity path a capture uses,
// loads and verifies them, compares them, and then measures which known consumer
// calls the changes actually affect. Every figure is produced by this process.
// The catalogue and the workflows are synthetic: no AgentWeb metadata is used.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"mapguard/internal/contract"
	"mapguard/internal/fixture"
	"mapguard/internal/snapshot"
)

const (
	maps          = 2500
	actions       = 10
	params        = 8
	changedMaps   = 1
	consumerCalls = 100000
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "mapdemo: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	root, err := os.MkdirTemp("", "mapguard-demo-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(root)

	baseDir := filepath.Join(root, "base")
	candDir := filepath.Join(root, "candidate")
	if err := fixture.Write(baseDir, "cap-base", maps, actions, params, 0); err != nil {
		return err
	}
	// A genuinely unseen candidate: the changed map has one more required input.
	if err := fixture.Write(candDir, "cap-candidate", maps, actions, params, changedMaps); err != nil {
		return err
	}
	manifestPath := filepath.Join(root, "workflows.json")
	if err := os.WriteFile(manifestPath, fixture.ConsumersJSON(consumerCalls, maps, actions), 0o644); err != nil {
		return err
	}
	consumers, err := contract.LoadConsumers(manifestPath)
	if err != nil {
		return err
	}

	start := time.Now()
	before, err := snapshot.Load(baseDir)
	if err != nil {
		return err
	}
	after, err := snapshot.Load(candDir)
	if err != nil {
		return err
	}
	loadTime := time.Since(start)

	// A fresh cache each time: the candidate is never primed, so the numbers
	// below are what a first run against a new catalogue costs.
	var compareTime, impactTime time.Duration
	var report contract.Report
	for i := 0; i < 3; i++ {
		start = time.Now()
		report = contract.NewCache().Check(before, after, contract.Policy{})
		if d := time.Since(start); i == 0 || d < compareTime {
			compareTime = d
		}

		start = time.Now()
		contract.NewCache().Impact(before, after, contract.Policy{}, consumers)
		if d := time.Since(start); i == 0 || d < impactTime {
			impactTime = d
		}
	}
	impact := contract.NewCache().Impact(before, after, contract.Policy{}, consumers)

	fmt.Printf("MapGuard: consumer impact of an Action Map change\n")
	fmt.Printf("workload: SYNTHETIC catalogue, %d maps / %d actions / %d parameters\n",
		maps, maps*actions, maps*actions*params)
	fmt.Printf("consumers: SYNTHETIC manifest, %d workflow calls\n\n", consumerCalls)

	fmt.Printf("load and verify both snapshots   %10s\n", loadTime.Round(time.Millisecond))
	fmt.Printf("catalogue comparison             %10s\n", compareTime.Round(time.Millisecond))
	fmt.Printf("comparison with impact analysis  %10s\n", impactTime.Round(time.Millisecond))
	fmt.Printf("impact analysis alone            %10s\n\n",
		(impactTime - compareTime).Round(time.Millisecond))

	fmt.Printf("catalogue:\n")
	fmt.Printf("  maps compared                  %10d\n", report.Coverage.MapsCompared)
	fmt.Printf("  maps changed                  %10d\n", changedMaps)
	fmt.Printf("  findings                     %10d\n\n", len(report.Findings))

	for _, f := range report.Findings {
		if f.Severity != contract.Breaking {
			continue
		}
		fmt.Printf("%s %s\n", f.Severity, f.RuleID)
		fmt.Printf("  %s %s %s\n", f.MapKey, f.Action, f.Param)
		fmt.Printf("  %s\n", wrap(f.Explanation, 68, "  "))
		if f.Witness != "" {
			fmt.Printf("  witness: %s\n", f.Witness)
		}
		fmt.Println()
	}

	c := impact.Counts
	fmt.Printf("consumer impact over %d calls in %d workflows:\n", impact.Calls, impact.Workflows)
	fmt.Printf("  %-14s %8d\n", "incompatible", c.Incompatible)
	fmt.Printf("  %-14s %8d\n", "needs review", c.Review)
	fmt.Printf("  %-14s %8d\n", "compatible", c.Compatible)
	fmt.Printf("  %-14s %8d\n", "unaffected", c.Unaffected)
	fmt.Printf("  %-14s %8d\n\n", "unknown", c.Unknown)

	// Show one call from each class that the change actually reaches, so the
	// difference between the classes is concrete rather than a count.
	shown := map[contract.ImpactClass]bool{}
	fmt.Printf("representative calls:\n")
	for _, im := range impact.Impacts {
		if shown[im.Class] {
			continue
		}
		shown[im.Class] = true
		fmt.Printf("  %-13s %s call %d -> %s %s\n", im.Class, im.Workflow, im.Ordinal, im.MapKey, im.Action)
		for _, r := range im.Reasons {
			fmt.Printf("     %s: %s\n", r.RuleID, wrap(r.Detail, 62, "     "))
			if r.Witness != "" {
				fmt.Printf("     witness: %s\n", r.Witness)
			}
		}
		if len(shown) == 4 {
			break
		}
	}
	fmt.Println()

	for _, note := range impact.Notes {
		fmt.Printf("note: %s\n", wrap(note, 70, "      "))
	}
	return incompleteCase(root, before, after)
}

// incompleteCase publishes a capture that timed out part way through and shows
// what MapGuard does with it: the comparison becomes inconclusive, no removal is
// claimed, and a call on the map that was never observed is unknown rather than
// unaffected. This is the guarantee that a timeout cannot become a green build.
func incompleteCase(root string, before, after snapshot.Snapshot) error {
	partialDir := filepath.Join(root, "incomplete")

	m := after.Manifest
	m.CaptureID = "cap-incomplete"
	m.Coverage.Status = snapshot.CoverageIncomplete
	m.Coverage.Reason = "a network timeout interrupted the capture"
	kept := make([]snapshot.Observation, 0, len(m.Observations))
	for _, obs := range m.Observations {
		if obs.MapKey == "map-0000.example.com" {
			continue // the map the change was on was never observed
		}
		kept = append(kept, obs)
	}
	m.Observations = kept
	if err := snapshot.Publish(partialDir, m, after.Raw); err != nil {
		return err
	}
	partial, err := snapshot.Load(partialDir)
	if err != nil {
		return err
	}

	fmt.Printf("\n--- incomplete capture ---\n")
	fmt.Printf("published a capture that timed out: %d observations, coverage=%s\n",
		len(partial.Manifest.Observations), partial.Manifest.Coverage.Status)

	report := contract.NewCache().Check(before, partial, contract.Policy{})
	fmt.Printf("comparison coverage unknown: %v\n", report.Coverage.Unknown)
	fmt.Printf("maps claimed removed:        %d\n", len(report.Coverage.Removed))
	for _, note := range report.Coverage.Notes {
		fmt.Printf("  note: %s\n", wrap(note, 70, "        "))
	}
	for _, f := range report.Findings {
		if f.RuleID == contract.RuleMapAbsenceUnconfirmed {
			fmt.Printf("  %s: %s\n", f.RuleID, wrap(f.Explanation, 60, "    "))
			break
		}
	}

	calls := contract.Consumers{Calls: []contract.Call{
		{Workflow: "search-workflow", MapKey: "map-0000.example.com", Action: "action_00",
			Inputs: []contract.Input{{Name: "param_00", Kind: contract.ValueLiteral, Value: "value"}}},
	}}
	impact := contract.NewCache().Impact(before, partial, contract.Policy{}, calls)
	if len(impact.Impacts) == 0 {
		return fmt.Errorf("an incomplete capture produced no verdict for an unobserved map")
	}
	fmt.Printf("a call on the unobserved map is: %s\n", impact.Impacts[0].Class)
	fmt.Printf("report is conclusive:        %v\n", !impact.Unknown())
	return nil
}

// wrap breaks a sentence across lines so the output stays readable in a
// terminal without depending on its width.
func wrap(s string, width int, indent string) string {
	var out strings.Builder
	line := 0
	for i, word := range strings.Fields(s) {
		if line > 0 && line+len(word)+1 > width {
			out.WriteString("\n" + indent)
			line = 0
		} else if i > 0 {
			out.WriteString(" ")
			line++
		}
		out.WriteString(word)
		line += len(word)
	}
	return out.String()
}
