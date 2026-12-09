package gcppermtable

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
)

// WriteReport writes the report of the offline check: the refused needs, what each role of
// each agent identity grants beyond its entries, the accounts that the table does not name,
// and the problems. It returns the number of problems.
func WriteReport(w io.Writer, table Table, report Report) int {
	writeRefused(w, table, report.Entries)
	writeUnverified(w, table, report.Entries)
	writeFindings(w, report.Findings)
	if len(report.Unjudged) > 0 {
		fmt.Fprintln(w, "\nNot judged, because the table names no call of theirs:")
		for _, identity := range slices.Sorted(maps.Keys(report.Unjudged)) {
			fmt.Fprintf(w, "  %s: %s\n", identity, strings.Join(report.Unjudged[identity], ", "))
		}
	}
	if len(report.Problems) > 0 {
		fmt.Fprintf(w, "\n%d problems:\n", len(report.Problems))
		for _, problem := range report.Problems {
			fmt.Fprintln(w, "  "+problem)
		}
	}
	return len(report.Problems)
}

func writeRefused(w io.Writer, table Table, results []EntryResult) {
	refused := 0
	for _, result := range results {
		if len(result.Refused) > 0 {
			refused++
		}
	}
	fmt.Fprintf(w, "\nRefused entries: %d\n", refused)
	for _, result := range results {
		if len(result.Refused) == 0 {
			continue
		}
		entry := table.Entries[result.Entry]
		fmt.Fprintf(w, "  entry %d (%s)", result.Entry+1, entry.Title())
		if entry.Gap != "" {
			fmt.Fprintf(w, ", known gap %s", entry.Gap)
		}
		fmt.Fprintln(w)
		for _, verdict := range result.Refused {
			fmt.Fprintf(w, "    %s %s on %s: %s\n", verdict.Identity, verdict.Permission,
				resourceLabel(verdict.Resource), verdict.Reason)
		}
	}
}

// writeUnverified lists the needs that only a binding with a condition that the check
// cannot evaluate grants; `clanker gcp audit troubleshoot` checks them live.
func writeUnverified(w io.Writer, table Table, results []EntryResult) {
	var lines []string
	for _, result := range results {
		for _, verdict := range result.Unverified {
			lines = append(lines, fmt.Sprintf("  entry %d (%s): %s %s on %s, by %s",
				result.Entry+1, table.Entries[result.Entry].Title(), verdict.Identity,
				verdict.Permission, resourceLabel(verdict.Resource),
				strings.Join(verdict.By, ", ")))
		}
	}
	if len(lines) == 0 {
		return
	}
	fmt.Fprintf(w, "\nGranted only if a condition holds that this check cannot evaluate "+
		"(%d):\n%s\n", len(lines), strings.Join(lines, "\n"))
}

func resourceLabel(resource string) string {
	if resource == "" {
		return "the project"
	}
	return resource
}

func writeFindings(w io.Writer, findings []RoleFinding) {
	fmt.Fprintln(w, "\nWhat each role of an agent identity grants beyond its entries:")
	for _, finding := range findings {
		fmt.Fprintf(w, "  %s %s (%s): %d needed, %d more", finding.Identity, finding.Role,
			strings.Join(slices.Compact(finding.Levels), ", "), finding.Needed,
			len(finding.Surplus))
		if len(finding.Surplus) > 0 {
			fmt.Fprintf(w, " (%s)", byService(finding.Surplus))
		}
		if finding.Listed != nil {
			fmt.Fprintf(w, "; listed overgrant %s", finding.Listed.Issue)
		}
		fmt.Fprintln(w)
		for _, gated := range finding.Gated {
			fmt.Fprintln(w, "      sensitive: "+gated)
		}
	}
}

// shownServices is how many services a line of the report names.
const shownServices = 6

// byService counts permissions by their service, most first.
func byService(permissions []string) string {
	counts := map[string]int{}
	for _, permission := range permissions {
		service, _, _ := strings.Cut(permission, ".")
		counts[service]++
	}
	services := slices.SortedFunc(maps.Keys(counts), func(a, b string) int {
		if counts[a] != counts[b] {
			return counts[b] - counts[a]
		}
		return strings.Compare(a, b)
	})
	parts := make([]string, 0, shownServices+1)
	for i, service := range services {
		if i == shownServices {
			parts = append(parts, fmt.Sprintf("%d more services", len(services)-i))
			break
		}
		parts = append(parts, fmt.Sprintf("%s %d", service, counts[service]))
	}
	return strings.Join(parts, ", ")
}
