// Package gcpsurvey reads a Google Cloud project and reports what the home stack of S.R.C.
// needs from it: the permissions of the person, whether the person can create the IAM deny
// policy of the guard, the organization policies that block a part of the plan, the APIs
// that are not enabled, the Arm machines and the CPU quota of a region, and, when the person
// asks, whether a Gemini model answers on Vertex AI. It only reads: it makes no change, it
// enables no API and it creates nothing. The one call of the model costs a fraction of a
// cent.
package gcpsurvey

// The answers of a check.
const (
	Yes     = "yes"
	No      = "no"
	Unknown = "unknown"
	// Check says that the survey cannot tell, and a person checks.
	Check = "check"
)

// Report is the result of a survey. Each section says why it was not checked, when it was
// not.
type Report struct {
	Project     string      `json:"project"`
	Region      string      `json:"region"`
	APIs        APIs        `json:"apis"`
	Permissions Permissions `json:"permissions"`
	DenyGuard   DenyGuard   `json:"deny_guard"`
	Policies    Policies    `json:"policies"`
	Capacity    Capacity    `json:"capacity"`
	Model       Model       `json:"model"`
}

// APIs are the APIs that the home stack needs and that the project has not enabled.
type APIs struct {
	Needed  []string `json:"needed"`
	Missing []string `json:"missing"`
	Error   string   `json:"error,omitempty"`
}

// Permissions are the permissions that the home stack needs, and whether the person has
// each one on the project.
type Permissions struct {
	List  []Permission `json:"list"`
	Error string       `json:"error,omitempty"`
}

// Permission is one permission. Has is Yes, No or Unknown. Why says why it is Unknown: Google
// did not accept its name for the project, or it is a permission of a bucket, which a test
// of the project cannot answer.
type Permission struct {
	Name string `json:"name"`
	Area string `json:"area"`
	Has  string `json:"has"`
	Why  string `json:"why,omitempty"`
}

// DenyGuard says whether the person can create the IAM deny policy of the guard
// (iam.denypolicies.create): on the organization, when the project has one, and on the
// project. Each answer is Yes, No or Unknown; OnOrganization is "" without an organization.
type DenyGuard struct {
	Organization   string `json:"organization,omitempty"`
	OnOrganization string `json:"on_organization,omitempty"`
	OnProject      string `json:"on_project"`
	Error          string `json:"error,omitempty"`
}

// Policies are the effective organization policies of the project for the constraints that
// can touch the plan.
type Policies struct {
	List  []Policy `json:"list"`
	Error string   `json:"error,omitempty"`
}

// Policy is the effective policy of one constraint. Blocks is Yes, No, Check or Unknown,
// and Why says what part of the plan it touches.
type Policy struct {
	Constraint string `json:"constraint"`
	Effect     string `json:"effect"`
	Blocks     string `json:"blocks"`
	Why        string `json:"why"`
}

// Capacity is what a region offers for the core on Arm: the C4A and T2A machine types of
// each zone, and the regional quotas of CPUs.
type Capacity struct {
	Zones  []Zone  `json:"zones"`
	Quotas []Quota `json:"quotas"`
	Error  string  `json:"error,omitempty"`
}

// Zone is one zone of the region.
type Zone struct {
	Name string `json:"name"`
	C4A  bool   `json:"c4a"`
	T2A  bool   `json:"t2a"`
}

// Quota is one regional quota.
type Quota struct {
	Metric string  `json:"metric"`
	Limit  float64 `json:"limit"`
	Usage  float64 `json:"usage"`
}

// Model is the check of a Gemini model on Vertex AI. Answers is Yes or No when the survey
// called the model, and "" when it did not. Status is the HTTP status of the answer, or 0
// when no answer came; the report leaves it out, as Detail names it.
type Model struct {
	Model   string `json:"model"`
	Answers string `json:"answers,omitempty"`
	Detail  string `json:"detail,omitempty"`
	Status  int    `json:"-"`
}
