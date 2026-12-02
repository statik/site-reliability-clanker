package setup

import (
	"context"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/route53"
	route53types "github.com/aws/aws-sdk-go-v2/service/route53/types"
)

var zoneIDPattern = regexp.MustCompile(`^Z[0-9A-Z]{1,32}$`)

// Zone is a public Route 53 zone of the account. The installer puts the names of the core
// and of Keycloak in it, and validates their certificate with records in it.
type Zone struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Delegated is true when the name servers of the zone are the ones that the parent zone
	// names for its domain. An account can hold two zones with one name, and only the
	// delegated one answers on the internet.
	Delegated bool   `json:"delegated"`
	Reason    string `json:"reason,omitempty"`
}

// LookupNS returns the name servers of a domain as the internet sees them. Tests replace it.
var LookupNS = net.DefaultResolver.LookupNS

// Zones lists the public Route 53 zones of the account and checks the delegation of each.
func (a AWS) Zones(ctx context.Context) ([]Zone, error) {
	found, err := a.publicZones(ctx)
	if err != nil {
		return nil, fmt.Errorf("list the public zones of Route 53: %w", err)
	}
	zones := make([]Zone, 0, len(found))
	for _, one := range found {
		zone, err := a.zone(ctx, strings.TrimPrefix(aws.ToString(one.Id), "/hostedzone/"),
			strings.TrimSuffix(aws.ToString(one.Name), "."))
		if err != nil {
			return nil, err
		}
		zones = append(zones, zone)
	}
	slices.SortFunc(zones, func(x, y Zone) int { return strings.Compare(x.Name, y.Name) })
	return zones, nil
}

// publicZones lists the hosted zones of the account that are not private.
func (a AWS) publicZones(ctx context.Context) ([]route53types.HostedZone, error) {
	client, err := sdkClient(ctx, a, "", newRoute53)
	if err != nil {
		return nil, err
	}
	found := []route53types.HostedZone{}
	pages := route53.NewListHostedZonesPaginator(client, &route53.ListHostedZonesInput{})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, a.sdkFailure(err)
		}
		for _, zone := range page.HostedZones {
			if zone.Config == nil || !zone.Config.PrivateZone {
				found = append(found, zone)
			}
		}
	}
	return found, nil
}

// hostedZone reads one hosted zone with the name servers of its delegation set.
func (a AWS) hostedZone(ctx context.Context, id string) (*route53.GetHostedZoneOutput, error) {
	client, err := sdkClient(ctx, a, "", newRoute53)
	if err != nil {
		return nil, err
	}
	answer, err := client.GetHostedZone(ctx, &route53.GetHostedZoneInput{Id: aws.String(id)})
	if err != nil {
		return nil, a.sdkFailure(err)
	}
	return answer, nil
}

// PublicZone returns one zone of the account with the check of its delegation.
func (a AWS) PublicZone(ctx context.Context, id string) (Zone, error) {
	if !zoneIDPattern.MatchString(id) {
		return Zone{}, fmt.Errorf("the zone ID %q is not valid: use an ID such as Z0123EXAMPLE",
			id)
	}
	found, err := a.hostedZone(ctx, id)
	if err != nil {
		return Zone{}, fmt.Errorf("read the zone %s: %w", id, err)
	}
	if found.HostedZone == nil {
		return Zone{}, fmt.Errorf("read the zone %s: Route 53 gave no zone", id)
	}
	if found.HostedZone.Config != nil && found.HostedZone.Config.PrivateZone {
		return Zone{}, fmt.Errorf("the zone %s is private: the certificate needs a public zone",
			id)
	}
	return a.zone(ctx, id, strings.TrimSuffix(aws.ToString(found.HostedZone.Name), "."))
}

// zone compares the name servers of the zone with the name servers of its domain.
func (a AWS) zone(ctx context.Context, id, name string) (Zone, error) {
	zone := Zone{ID: id, Name: name}
	found, err := a.hostedZone(ctx, id)
	if err != nil {
		return Zone{}, fmt.Errorf("read the name servers of the zone %s: %w", id, err)
	}
	own := []string{}
	if found.DelegationSet != nil {
		own = found.DelegationSet.NameServers
	}
	published, err := LookupNS(ctx, name)
	if err != nil {
		zone.Reason = fmt.Sprintf("the name servers of %s were not found on the internet: %v",
			name, err)
		return zone, nil
	}
	internet := make([]string, 0, len(published))
	for _, server := range published {
		internet = append(internet, server.Host)
	}
	if sameServers(own, internet) {
		zone.Delegated = true
		return zone, nil
	}
	zone.Reason = fmt.Sprintf("the parent zone names other name servers for %s: this zone "+
		"does not answer on the internet, so the certificate cannot be validated", name)
	return zone, nil
}

func sameServers(a, b []string) bool {
	normal := func(names []string) []string {
		out := make([]string, 0, len(names))
		for _, name := range names {
			out = append(out, strings.ToLower(strings.TrimSuffix(name, ".")))
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	return len(a) > 0 && slices.Equal(normal(a), normal(b))
}
