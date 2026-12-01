// Package awsdenial explains why AWS refused a call. An error of AWS points at the reason in
// one of two ways: an authorization ID, which GetRequestAuthorizationDetails of the IAM
// toolbox reads, or an encoded authorization failure message, which
// sts:DecodeAuthorizationMessage decodes. The package finds both in the text of an error,
// fetches the details with the AWS SDK and writes the reason in a few plain lines.
package awsdenial

import (
	"regexp"
	"slices"
)

// MaxRefs is the largest number of references that Find returns. The text comes from a
// program, and each reference costs a call to AWS.
const MaxRefs = 5

// Ref points at the reason of one refusal.
type Ref struct {
	// ID is an authorization ID for GetRequestAuthorizationDetails.
	ID string
	// Region is the region of the refusal, from the link to the console. It is empty when
	// the text names no region.
	Region string
	// Encoded is an encoded authorization failure message for
	// sts:DecodeAuthorizationMessage. A Ref has an ID or an encoded message, not both.
	Encoded string
}

var (
	// consoleLink matches the link of an error to the authorization details in the IAM
	// console, which names the region of the refusal. It is one word, so a wrapped line or
	// the frame of an OpenTofu error does not break it.
	consoleLink = regexp.MustCompile(
		`[?&]region=([a-z0-9-]+)[^\s#]*#/authorization-details/([a-z0-9]+)`)
	// idText matches the ID at the end of the error. OpenTofu can wrap a long line and put
	// its frame │ at the start of the next one.
	idText = regexp.MustCompile(`authorization[\s│]+id:[\s│]*([a-z0-9]+)`)
	// encodedText matches an encoded authorization failure message, as EC2 gives it.
	encodedText = regexp.MustCompile(
		`Encoded authorization failure message:[\s│]*([A-Za-z0-9_+/=-]+)`)
	// regionPattern is the form of a region, such as us-east-1 or us-gov-west-1.
	regionPattern = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]$`)
	// refusalText matches the text of a refusal of AWS, and not the reasons that this package
	// writes.
	refusalText = regexp.MustCompile(`AccessDenied|UnauthorizedOperation|not authorized to ` +
		`perform`)
)

// ID lengths that Find accepts. The IDs of AWS have 25 lowercase letters and digits.
const (
	minIDLength = 16
	maxIDLength = 64
)

// located is a reference at its position in a text.
type located struct {
	at  int
	ref Ref
}

// Find returns the references in text, each ID once, in the order of the text, and at most
// MaxRefs. An ID that a link to the console names gets the region of the link.
func Find(text string) []Ref {
	all, regions := locate(text)
	slices.SortStableFunc(all, func(a, b located) int { return a.at - b.at })
	refs := []Ref{}
	seen := map[Ref]bool{}
	for _, l := range all {
		if seen[l.ref] {
			continue
		}
		seen[l.ref] = true
		l.ref.Region = regions[l.ref.ID]
		refs = append(refs, l.ref)
		if len(refs) == MaxRefs {
			break
		}
	}
	return refs
}

// locate returns each reference in text at its position, and the region of each ID that a
// link to the console names.
func locate(text string) ([]located, map[string]string) {
	all := []located{}
	regions := map[string]string{}
	for _, match := range consoleLink.FindAllStringSubmatchIndex(text, -1) {
		region, id := text[match[2]:match[3]], text[match[4]:match[5]]
		if validID(id) && regionPattern.MatchString(region) {
			regions[id] = region
			all = append(all, located{at: match[0], ref: Ref{ID: id}})
		}
	}
	for _, match := range idText.FindAllStringSubmatchIndex(text, -1) {
		if id := text[match[2]:match[3]]; validID(id) {
			all = append(all, located{at: match[0], ref: Ref{ID: id}})
		}
	}
	for _, match := range encodedText.FindAllStringSubmatchIndex(text, -1) {
		all = append(all, located{at: match[0], ref: Ref{Encoded: text[match[2]:match[3]]}})
	}
	return all, regions
}

// Refused reports whether text holds a refusal of AWS, with or without a reference.
func Refused(text string) bool { return refusalText.MatchString(text) }

func validID(id string) bool {
	return len(id) >= minIDLength && len(id) <= maxIDLength
}
