package record

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Summary aggregates logged decisions.
type Summary struct {
	Total        int
	ByTier       map[string]int
	ByReason     map[string]int // keyed by the base reason, without /no-change or +unavailable
	ByCLI        map[string]int
	ByEffort     map[string]int // "unchanged" counts turns where the CLI's setting was kept
	ByClassifier map[string]int // "none" counts turns no classifier was asked for
	// PerClassifier compares the classifiers on the turns each one answered.
	PerClassifier map[string]ClassifierStats
	// CostUnreported counts answered turns whose provider gave no cost, so TotalCost is a
	// lower bound when it is not zero.
	CostUnreported     int
	ClassifierFailures int
	Changed            int // turns that ran on a different tier from the one before
	// Latency and confidence cover only turns the classifier actually answered.
	LatencyP50MS, LatencyP95MS int64
	MeanConfidence             float64
	TotalCost                  float64
}

// ClassifierStats summarises one classifier's answered turns.
type ClassifierStats struct {
	LatencyP50MS   int64
	MeanConfidence float64
}

func baseReason(reason string) string {
	reason, _, _ = strings.Cut(reason, "/")
	reason, _, _ = strings.Cut(reason, "+")
	return reason
}

func Summarize(ds []Decision) Summary {
	s := Summary{ByTier: map[string]int{}, ByReason: map[string]int{}, ByCLI: map[string]int{}, ByEffort: map[string]int{},
		ByClassifier: map[string]int{}, PerClassifier: map[string]ClassifierStats{}}
	latencyBy, confidenceBy := map[string][]int64{}, map[string][]float64{}
	var latencies []int64
	var confidenceSum float64
	confidenceCount := 0
	for _, d := range ds {
		s.Total++
		s.ByTier[d.Tier]++
		s.ByCLI[d.CLI]++
		if d.Effort == "" {
			s.ByEffort["unchanged"]++
		} else {
			s.ByEffort[d.Effort]++
		}
		classifier := d.Classifier
		if classifier == "" {
			classifier = "none"
		}
		s.ByClassifier[classifier]++
		if d.Classifier != "" {
			if d.LatencyMS > 0 {
				latencyBy[d.Classifier] = append(latencyBy[d.Classifier], d.LatencyMS)
			}
			if d.Confidence != nil {
				confidenceBy[d.Classifier] = append(confidenceBy[d.Classifier], *d.Confidence)
			}
		}
		// Entries logged before cost reporting was tracked carry a cost but no flag.
		if d.LatencyMS > 0 && !d.CostReported && d.Cost == 0 {
			s.CostUnreported++
		}
		reason := baseReason(d.Reason)
		s.ByReason[reason]++
		if reason == "classifier-unavailable" {
			s.ClassifierFailures++
		}
		if d.Tier != d.CurrentTier {
			s.Changed++
		}
		if d.LatencyMS > 0 {
			latencies = append(latencies, d.LatencyMS)
		}
		if d.Confidence != nil {
			confidenceSum += *d.Confidence
			confidenceCount++
		}
		s.TotalCost += d.Cost
	}
	if confidenceCount > 0 {
		s.MeanConfidence = confidenceSum / float64(confidenceCount)
	}
	percentile := func(values []int64, p float64) int64 {
		if len(values) == 0 {
			return 0
		}
		sorted := slices.Clone(values)
		slices.Sort(sorted)
		return sorted[int(math.Ceil(p*float64(len(sorted))))-1]
	}
	s.LatencyP50MS, s.LatencyP95MS = percentile(latencies, 0.50), percentile(latencies, 0.95)
	for name := range s.ByClassifier {
		if name == "none" {
			continue
		}
		stats := ClassifierStats{LatencyP50MS: percentile(latencyBy[name], 0.50)}
		for _, c := range confidenceBy[name] {
			stats.MeanConfidence += c / float64(len(confidenceBy[name]))
		}
		s.PerClassifier[name] = stats
	}
	return s
}

func FormatSummary(s Summary) string {
	if s.Total == 0 {
		return "No routing decisions recorded yet."
	}
	share := func(n int) string { return fmt.Sprintf("%5d  %3.0f%%", n, 100*float64(n)/float64(s.Total)) }
	var out strings.Builder
	fmt.Fprintf(&out, "%d routed turns\n\nTier\n", s.Total)
	for _, tier := range []string{"fast", "balanced", "strong", "long"} {
		if n := s.ByTier[tier]; n > 0 {
			fmt.Fprintf(&out, "  %-36s %s\n", tier, share(n))
		}
	}
	section := func(title string, counts map[string]int) {
		keys := make([]string, 0, len(counts))
		for k := range counts {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			if counts[keys[i]] != counts[keys[j]] {
				return counts[keys[i]] > counts[keys[j]]
			}
			return keys[i] < keys[j]
		})
		fmt.Fprintf(&out, "\n%s\n", title)
		for _, k := range keys {
			fmt.Fprintf(&out, "  %-36s %s\n", k, share(counts[k]))
		}
	}
	fmt.Fprint(&out, "\nClassifier\n")
	names := make([]string, 0, len(s.ByClassifier))
	for name := range s.ByClassifier {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		line := fmt.Sprintf("  %-36s %s", name, share(s.ByClassifier[name]))
		if stats, ok := s.PerClassifier[name]; ok {
			line += fmt.Sprintf("   p50 %d ms   confidence %.2f", stats.LatencyP50MS, stats.MeanConfidence)
		}
		fmt.Fprintln(&out, line)
	}
	section("Effort", s.ByEffort)
	section("Reason", s.ByReason)
	section("CLI", s.ByCLI)
	fmt.Fprintf(&out, "\nTier changed on %d of %d turns\n", s.Changed, s.Total)
	fmt.Fprintf(&out, "Classifier gave no answer on %d of %d turns\n", s.ClassifierFailures, s.Total)
	fmt.Fprintf(&out, "Classifier latency: p50 %d ms, p95 %d ms\n", s.LatencyP50MS, s.LatencyP95MS)
	fmt.Fprintf(&out, "Mean confidence: %.2f\n", s.MeanConfidence)
	fmt.Fprintf(&out, "Classifier cost: $%.6f", s.TotalCost)
	if s.CostUnreported == 1 {
		fmt.Fprint(&out, " (not reported for 1 turn)")
	} else if s.CostUnreported > 1 {
		fmt.Fprintf(&out, " (not reported for %d turns)", s.CostUnreported)
	}
	return out.String()
}

var sincePattern = regexp.MustCompile(`^(\d+)([dh])$`)

// ParseSince turns "7d" or "12h" into a cutoff time. "" means all time.
func ParseSince(value string, now time.Time) (time.Time, error) {
	if value == "" {
		return time.Time{}, nil
	}
	m := sincePattern.FindStringSubmatch(value)
	if m == nil {
		return time.Time{}, fmt.Errorf("--since wants a number of days or hours such as 7d or 12h, got %q", value)
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return time.Time{}, err
	}
	unit := time.Hour
	if m[2] == "d" {
		unit = 24 * time.Hour
	}
	return now.Add(-time.Duration(n) * unit), nil
}
