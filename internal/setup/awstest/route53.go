package awstest

import (
	"encoding/xml"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Zone is a hosted zone of Route 53.
type Zone struct {
	// ID is the ID without /hostedzone/.
	ID string
	// Name ends with a dot.
	Name        string
	Private     bool
	NameServers []string
	// Records are the names of the records of the zone, each with a final dot, in order.
	Records []string
}

var route53Routes = []route{
	{method: http.MethodGet, path: regexp.MustCompile(`^/2013-04-01/hostedzone$`),
		service: "route53", operation: "ListHostedZones"},
	{method: http.MethodGet, path: regexp.MustCompile(`^/2013-04-01/hostedzone/(?P<Id>[^/]+)$`),
		service: "route53", operation: "GetHostedZone"},
	{method: http.MethodGet,
		path:    regexp.MustCompile(`^/2013-04-01/hostedzone/(?P<Id>[^/]+)/rrset/?$`),
		service: "route53", operation: "ListResourceRecordSets"},
}

func init() {
	register("route53", map[string]handler{
		"ListHostedZones":        (*Account).listHostedZones,
		"GetHostedZone":          (*Account).getHostedZone,
		"ListResourceRecordSets": (*Account).listResourceRecordSets,
	})
}

type hostedZone struct {
	ID        string `xml:"Id"`
	Name      string `xml:"Name"`
	Reference string `xml:"CallerReference"`
	Private   bool   `xml:"Config>PrivateZone"`
}

func (z Zone) answer() hostedZone {
	return hostedZone{ID: "/hostedzone/" + z.ID, Name: z.Name, Reference: "fixture-" + z.ID,
		Private: z.Private}
}

func (a *Account) listHostedZones(req *request) (any, error) {
	zones := []hostedZone{}
	for _, zone := range a.Zones {
		zones = append(zones, zone.answer())
	}
	items, next, err := page(zones, req.Params.Get("marker"), a.pageSize())
	return struct {
		XMLName   xml.Name     `xml:"ListHostedZonesResponse"`
		Zones     []hostedZone `xml:"HostedZones>HostedZone"`
		Truncated bool         `xml:"IsTruncated"`
		Next      string       `xml:"NextMarker,omitempty"`
		MaxItems  int          `xml:"MaxItems"`
	}{Zones: items, Truncated: next != "", Next: next, MaxItems: a.pageSize()}, err
}

func (a *Account) zone(id string) (Zone, error) {
	id = strings.TrimPrefix(id, "/hostedzone/")
	for _, zone := range a.Zones {
		if zone.ID == id {
			return zone, nil
		}
	}
	return Zone{}, &Error{Status: http.StatusNotFound, Code: "NoSuchHostedZone",
		Message: "No hosted zone found with ID: " + id}
}

func (a *Account) getHostedZone(req *request) (any, error) {
	zone, err := a.zone(req.Params.Get("Id"))
	if err != nil {
		return nil, err
	}
	return struct {
		XMLName xml.Name   `xml:"GetHostedZoneResponse"`
		Zone    hostedZone `xml:"HostedZone"`
		Servers []string   `xml:"DelegationSet>NameServers>NameServer"`
	}{Zone: zone.answer(), Servers: zone.NameServers}, nil
}

// listResourceRecordSets lists the records of a zone from the name of the call on. Each
// record is of type A.
func (a *Account) listResourceRecordSets(req *request) (any, error) {
	zone, err := a.zone(req.Params.Get("Id"))
	if err != nil {
		return nil, err
	}
	type record struct {
		Name string `xml:"Name"`
		Type string `xml:"Type"`
	}
	start := 0
	if name := req.Params.Get("name"); name != "" {
		start = max(slices.Index(zone.Records, name), 0)
	}
	records := []record{}
	for _, name := range zone.Records {
		records = append(records, record{Name: name, Type: "A"})
	}
	items, next, err := page(records, strconv.Itoa(start), a.pageSize())
	answer := struct {
		XMLName   xml.Name `xml:"ListResourceRecordSetsResponse"`
		Records   []record `xml:"ResourceRecordSets>ResourceRecordSet"`
		Truncated bool     `xml:"IsTruncated"`
		NextName  string   `xml:"NextRecordName,omitempty"`
		NextType  string   `xml:"NextRecordType,omitempty"`
		MaxItems  int      `xml:"MaxItems"`
	}{Records: items, Truncated: next != "", MaxItems: a.pageSize()}
	if next != "" {
		index, _ := strconv.Atoi(next)
		answer.NextName, answer.NextType = zone.Records[index], "A"
	}
	return answer, err
}
