package gcpsurvey

import (
	"fmt"
	"io"
	"strings"
)

// Write prints the report as lines for a person.
func Write(w io.Writer, report Report) error {
	lines := []string{fmt.Sprintf("Survey of the project %s in %s. It only read: it changed "+
		"nothing.", report.Project, report.Region), ""}
	lines = append(lines, apiLines(report.APIs)...)
	lines = append(lines, permissionLines(report.Permissions)...)
	lines = append(lines, denyLines(report.DenyGuard)...)
	lines = append(lines, policyLines(report.Policies)...)
	lines = append(lines, capacityLines(report.Region, report.Capacity)...)
	lines = append(lines, modelLines(report.Model)...)
	_, err := io.WriteString(w, strings.Join(lines, "\n")+"\n")
	return err
}

func apiLines(apis APIs) []string {
	if apis.Error != "" {
		return []string{"APIs: not read: " + apis.Error, ""}
	}
	if len(apis.Missing) == 0 {
		return []string{fmt.Sprintf("APIs: all %d that the home stack needs are enabled.",
			len(apis.Needed)), ""}
	}
	lines := []string{fmt.Sprintf("APIs: %d of the %d that the home stack needs are not "+
		"enabled:", len(apis.Missing), len(apis.Needed))}
	for _, api := range apis.Missing {
		lines = append(lines, "  "+api)
	}
	return append(lines, "")
}

func permissionLines(permissions Permissions) []string {
	if permissions.Error != "" {
		return []string{"Permissions: " + permissions.Error, ""}
	}
	others, lacking := []string{}, 0
	for _, permission := range permissions.List {
		if permission.Has == Yes {
			continue
		}
		if permission.Has == No {
			lacking++
		}
		others = append(others, fmt.Sprintf("  %s: %s (%s)", permission.Area,
			permission.Name, answerText(permission)))
	}
	if len(others) == 0 {
		return []string{fmt.Sprintf("Permissions: you have all %d that the home stack needs.",
			len(permissions.List)), ""}
	}
	lines := []string{fmt.Sprintf("Permissions: you lack %d of the %d that the home stack "+
		"needs, and the survey cannot tell for %d:", lacking, len(permissions.List),
		len(others)-lacking)}
	return append(append(lines, others...), "")
}

func answerText(permission Permission) string {
	if permission.Has == Unknown {
		return permission.Why
	}
	return "missing"
}

func denyLines(guard DenyGuard) []string {
	lines := []string{"Deny guard: you can create IAM deny policies (" + denyPermission + "):"}
	lines = append(lines, "  on the project: "+guard.OnProject)
	switch {
	case guard.Organization != "":
		lines = append(lines, "  on the organization "+guard.Organization+": "+
			guard.OnOrganization)
	case guard.OnOrganization == "":
		lines = append(lines, "  the project has no organization")
	default:
		lines = append(lines, "  on the organization: "+guard.OnOrganization)
	}
	if guard.Error != "" {
		lines = append(lines, "  "+guard.Error)
	}
	return append(lines, "")
}

func policyLines(policies Policies) []string {
	if policies.Error != "" {
		return []string{"Organization policies: " + policies.Error, ""}
	}
	lines := []string{"Organization policies (blocks a part of the plan?):"}
	for _, policy := range policies.List {
		lines = append(lines, fmt.Sprintf("  %s: %s. Blocks: %s, %s.", policy.Constraint,
			policy.Effect, policy.Blocks, policy.Why))
	}
	return append(lines, "")
}

func capacityLines(region string, capacity Capacity) []string {
	lines := []string{"Arm capacity in " + region + ":"}
	for _, zone := range capacity.Zones {
		lines = append(lines, fmt.Sprintf("  %s: C4A %s, T2A %s", zone.Name, yesNo(zone.C4A),
			yesNo(zone.T2A)))
	}
	for _, quota := range capacity.Quotas {
		lines = append(lines, fmt.Sprintf("  quota %s: %g used of %g", quota.Metric,
			quota.Usage, quota.Limit))
	}
	if capacity.Error != "" {
		lines = append(lines, "  "+capacity.Error)
	}
	return append(lines, "")
}

func modelLines(model Model) []string {
	if model.Answers == "" {
		return []string{"Model " + model.Model + " on Vertex AI: " + model.Detail}
	}
	return []string{fmt.Sprintf("Model %s on Vertex AI answers: %s. %s", model.Model,
		model.Answers, model.Detail)}
}
