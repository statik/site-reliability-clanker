package setup

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/statik/site-reliability-clanker/internal/price"
)

// PriceLine is the list price of one thing that runs all the time.
type PriceLine struct {
	Item   string  `json:"item"`
	Size   string  `json:"size"`
	Hourly float64 `json:"hourly_usd"`
	Weekly float64 `json:"weekly_usd"`
}

// PriceList holds on-demand list prices of one region, from the price list of package
// price.
type PriceList struct {
	Region  string      `json:"region"`
	Checked string      `json:"checked"`
	Lines   []PriceLine `json:"lines"`
}

// pricedPart is one thing of the home stack that runs all the time: the size that the
// table shows, and the size of the price list with the number of its units.
type pricedPart struct {
	item, size, key string
	units           float64
}

// homeStackParts names each thing of the home stack that runs all the time, with the size
// that AWS bills for it, for the chosen database.
func homeStackParts(db databaseShape) []pricedPart {
	class := cmp.Or(db.class, DefaultDatabaseClass)
	instance, storage, size := class, price.RDSStorageGiB, fmt.Sprintf("%d GiB gp3",
		databaseStorageGiB)
	if db.multiAZ {
		instance, storage, size = class+price.MultiAZ, price.RDSStorageMultiAZGiB, size+", Multi-AZ"
	}
	return []pricedPart{
		{item: "Virtual machine of the control plane", size: "t4g.small", key: "t4g.small",
			units: 1},
		{item: "PostgreSQL database", size: instance, key: instance, units: 1},
		{item: "Storage of the database", size: size, key: storage, units: databaseStorageGiB},
		{item: "Internal load balancer", size: price.ApplicationLoadBalancer,
			key: price.ApplicationLoadBalancer, units: 1},
		{item: "Keycloak, the identity provider", size: price.FargateKeycloak,
			key: price.FargateKeycloak, units: 1},
		{item: "Key of the settings", size: price.KMSKey, key: price.KMSKey, units: 1},
	}
}

// homeStackPrices returns the lines of the home stack with their prices, for the chosen
// database. A size without a price is an error in this program, and it stops the program.
func homeStackPrices(db databaseShape) []PriceLine {
	lines := []PriceLine{}
	for _, part := range homeStackParts(db) {
		hourly, ok := price.AWS.Hourly(part.key)
		if !ok {
			panic("the price list of " + price.AWS.Region + " has no price for " + part.key)
		}
		hourly *= part.units
		lines = append(lines, PriceLine{Item: part.item, Size: part.size, Hourly: hourly,
			Weekly: hourly * price.HoursEachWeek})
	}
	return lines
}

// planTagKey is the tag that every resource of S.R.C. carries. Its value is the name of
// the environment. The removal finds the resources by this tag.
const planTagKey = "clanker_env"

// The parts of the plan that a run on an installation that exists can build, replace or
// add.
const (
	partCore         = "One virtual machine"
	partMachineImage = "One machine image and its snapshot"
	partRunners      = "Runners"
	partImages       = "Images"
	partBedrock      = "Access to Amazon Bedrock"
	partBootstrap    = "Layer 00-bootstrap"
	partParameters   = "Parameters"
	partDatabase     = "One PostgreSQL database"
)

// PlanItem is one thing that S.R.C. creates on AWS.
type PlanItem struct {
	What   string `json:"what"`
	Detail string `json:"detail"`
}

// AWSPlan is what the review shows for AWS: what the installer creates, where, with which
// tag and at which price, and what stops it from starting.
type AWSPlan struct {
	Network string `json:"network"`
	Access  string `json:"access"`
	// Model names the language model of the control plane, and who bills it.
	Model    string     `json:"model"`
	Creates  []PlanItem `json:"creates"`
	TagKey   string     `json:"tag_key"`
	TagValue string     `json:"tag_value"`
	Prices   PriceList  `json:"prices"`
	Weekly   float64    `json:"weekly_usd"`
	// NotPriced names what the estimate leaves out.
	NotPriced []string `json:"not_priced"`
	// Blocked says why the installer cannot start with these choices. Empty means it can.
	Blocked []string `json:"blocked"`
}

// awsPlan returns the plan for the choices of the state, or nil before the network is
// chosen. version is the release of this binary when the run deploys it, or "" for a build
// from the checkout of the state.
func awsPlan(state State, version string) *AWSPlan {
	if state.Target != TargetAWS || state.PlaceMode == "" {
		return nil
	}
	plan := AWSPlan{Network: "The network " + state.Network + ", which exists. S.R.C. " +
		"changes nothing in it.", TagKey: planTagKey, TagValue: state.Env,
		Prices: PriceList{Region: price.AWS.Region, Checked: price.AWS.Checked},
		NotPriced: []string{"the storage of the database above " +
			strconv.Itoa(databaseStorageGiB) + " GiB, as it grows",
			"the storage of the machine image and of its snapshot",
			"the capacity units of the load balancer", "the runner tasks on Fargate",
			"the transfer of the container images into the network",
			"the storage of the container images and of the two buckets"},
		Blocked: blockers(state, version)}
	plan.Access = accessText(state)
	if state.PlaceMode == PlaceNew {
		plan.Network = "A new network with the address range " + state.NetworkCIDR + "."
		plan.Creates = append(plan.Creates, PlanItem{"One network",
			state.NetworkCIDR + ", with private subnets and one NAT gateway"})
		plan.NotPriced = append(plan.NotPriced, "the NAT gateway of the new network")
	}
	zone := "the zone that you choose"
	if state.ZoneName != "" {
		zone = state.ZoneName
	}
	plan.Creates = append(plan.Creates,
		PlanItem{"Two names in " + zone, "src-" + state.Env + "." + zone + " for the control " +
			"plane and src-" + state.Env + "-idp." + zone + " for its identity provider, with " +
			"a TLS certificate that DNS records in the zone validate"},
		PlanItem{partCore, "t4g.small, in an auto scaling group of one, which " +
			"replaces a machine that fails. It runs the control plane as a Nanos unikernel."},
		PlanItem{partDatabase, databaseText(state.databaseShape())},
		PlanItem{partMachineImage, machineImageText(version, state.Nanos)},
		PlanItem{"One internal load balancer", "with TLS: a certificate and two names in " +
			"your DNS zone, one for the control plane and one for its identity provider"},
		PlanItem{"One identity provider", "Keycloak on Fargate with two users, for the " +
			"sign-in. S.R.C. does not manage it."},
		PlanItem{partRunners, "a container repository for the runner image and a Fargate " +
			"cluster for the short-lived runners, which run the jobs"},
		PlanItem{partImages, imagesText(version)},
		PlanItem{partBootstrap, "two buckets, for the state of the layers and for " +
			"the evidence, and the roles of the agents, which the control plane assumes"},
		PlanItem{"Log groups", "for the runners and for Keycloak, kept for 7 days"},
		PlanItem{"Roles", "one for the virtual machine, one for the runners and one for " +
			"Keycloak"},
		PlanItem{partParameters, "the settings of the control plane, in Parameter Store " +
			"below " + parameterPath(state.Env) + ", with a key that only the control " +
			"plane and Keycloak can use: the database URL, the signing key, the sign-in, " +
			"the inputs of the layers with the required tags, and " + modelParameters(state)},
		PlanItem{"Security groups", "the load balancer admits only " + admitted(state) +
			"; each other part admits only its callers"})
	plan.addModel(state)
	plan.Prices.Lines = homeStackPrices(state.databaseShape())
	for _, line := range plan.Prices.Lines {
		plan.Weekly += line.Weekly
	}
	return &plan
}

// databaseText says what the database is: its class, its zones and the days of its
// backups, or the defaults.
func databaseText(db databaseShape) string {
	class := cmp.Or(db.class, DefaultDatabaseClass)
	purpose := "a test environment"
	if class != DefaultDatabaseClass {
		purpose = "production"
	}
	zones := " in one zone"
	if db.multiAZ {
		zones = ", with a standby in a second zone that takes over when the first fails " +
			"(Multi-AZ)"
	}
	return class + ", the class for " + purpose + zones + ". It holds all state of the control " +
		"plane. " + storageText() + ". Its own parameter group ends a dead session within " +
		"a minute, and four alarms in CloudWatch watch its free storage, CPU credits, " +
		"connections and free memory. RDS keeps automatic backups for " +
		strconv.Itoa(cmp.Or(db.days, DefaultBackupDays)) + " days, with point-in-time restore, " +
		"and the deletion protection stays on until the removal turns it off."
}

// admitted names what the load balancer admits on 443 and 80.
func admitted(state State) string {
	sources := []string{"the address ranges of the network"}
	if len(state.AccessCIDRs) > 0 {
		sources = append(sources, "the access ranges "+strings.Join(state.AccessCIDRs, ", "))
	}
	if state.RouterGroup != "" {
		sources = append(sources, "the security group "+state.RouterGroup+" of the router "+
			"that the survey found")
	}
	if len(sources) == 1 {
		return sources[0]
	}
	return strings.Join(sources[:len(sources)-1], ", ") + " and " + sources[len(sources)-1]
}

// accessText says how a person reaches the control plane, which has no public address,
// and what the test from this machine found. The test is a fact, never a block.
func accessText(state State) string {
	text := "The control plane has no public address. You reach it through a private path " +
		"into the network, such as a router, a VPN, a peering or a transit gateway: the load " +
		"balancer admits " + admitted(state) + "."
	if state.Access == AccessTailscale {
		text += " The survey found a Tailscale subnet router that serves the network."
	}
	if state.Reach != nil {
		text += " The test from this machine: " + strings.TrimSuffix(state.Reach.Text, ".") + "."
	}
	return text
}

// modelParameters names the parameters of the language model.
func modelParameters(state State) string {
	if state.KeyChoice == ModelBedrock {
		return "the provider and the models of the language model"
	}
	return "the model key"
}

// addModel says which language model the control plane uses. Amazon Bedrock gets a line
// for the access of the role, and its tokens are not in the estimate.
func (plan *AWSPlan) addModel(state State) {
	switch state.KeyChoice {
	case ModelBedrock:
		plan.Model = "Amazon Bedrock in this account, " + state.Region + ": " +
			modelSummary(state.BedrockModels) + ". Bedrock bills each token to this account. " +
			budgetText(state.BedrockModels)
		profiles := slices.Sorted(maps.Keys(distinct(state.BedrockModels)))
		plan.Creates = append(plan.Creates, PlanItem{partBedrock, "the role " +
			"of the virtual machine may call the inference profiles " +
			strings.Join(profiles, ", ") + " in " + state.Region + " and the foundation " +
			"models that they route to. The control plane needs no model key."})
		plan.NotPriced = append(plan.NotPriced, "the tokens of the language model, which "+
			"Amazon Bedrock bills to this account for each token")
	case ModelHosted:
		plan.Model = "OpenRouter, with the key that you gave. OpenRouter bills each token."
	default:
		plan.Model = "Not chosen"
	}
}

// machineImageText says how the machine image of the core is made. nanos is the kernel that
// the person chose, or "" for the kernel of the release.
func machineImageText(version, nanos string) string {
	switch {
	case version == "":
		return "built on this machine with the ops tool, from the checkout"
	case nanos != "":
		return "made on this machine with the ops tool and Nanos " + nanos + " from the core " +
			"of the release " + version + ", which the checksum of the release proves"
	}
	return "the disk image of the release " + version + ", written into a snapshot of this " +
		"account with the AWS SDK and checked against the checksum of the release"
}

// imagesText says where the runner image and the images of the application come from.
func imagesText(version string) string {
	if version == "" {
		return "the runner image and the images of the application, built on this machine " +
			"for linux/arm64 from the checkout, in two container repositories"
	}
	return "the runner image and the images of the application of the release " + version +
		", copied by their digests into two container repositories"
}

// blockers says why the installer cannot start with the choices of the state. A build
// from a checkout needs the checkout; a run that deploys the release does not.
func blockers(state State, version string) []string {
	blocked := []string{}
	if state.PlaceMode == PlaceNew {
		blocked = append(blocked, "the installer does not create a network: choose a "+
			"network that exists")
	}
	switch {
	case version == "" && (state.ZoneID == "" || state.Source == ""):
		blocked = append(blocked, "choose the zone, the tags and the checkout in the step "+
			"Names and tags")
	case state.ZoneID == "":
		blocked = append(blocked, "choose the zone and the tags in the step Names and tags")
	}
	return blocked
}
