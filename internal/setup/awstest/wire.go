package awstest

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// protocol reads the calls of a service and writes its answers in its wire format.
type protocol struct {
	read       func(service string, r *http.Request) (*request, error)
	write      func(w http.ResponseWriter, out any)
	writeError func(w http.ResponseWriter, err *Error)
}

// protocols are the wire formats by the signing name of the service.
var protocols = map[string]protocol{
	"ec2":                  {read: readQuery, write: writeXML, writeError: writeEC2Error},
	"iam":                  {read: readQuery, write: writeXML, writeError: writeQueryError},
	"elasticloadbalancing": {read: readQuery, write: writeXML, writeError: writeQueryError},
	"autoscaling":          {read: readQuery, write: writeXML, writeError: writeQueryError},
	"rds":                  {read: readQuery, write: writeXML, writeError: writeQueryError},
	"ecr":                  {read: readJSON, write: writeJSON, writeError: writeJSONError},
	"logs":                 {read: readJSON, write: writeJSON, writeError: writeJSONError},
	"kms":                  {read: readJSON, write: writeJSON, writeError: writeJSONError},
	"organizations":        {read: readJSON, write: writeJSON, writeError: writeJSONError},
	"tagging":              {read: readCBOR, write: writeCBOR, writeError: writeCBORError},
	"ecs":                  {read: readJSON, write: writeJSON, writeError: writeJSONError},
	"ssm":                  {read: readJSON, write: writeJSON, writeError: writeJSONError},
	"servicequotas":        {read: readJSON, write: writeJSON, writeError: writeJSONError},
	"monitoring":           {read: readCBOR, write: writeCBOR, writeError: writeCBORError},
	"route53": {read: readREST(route53Routes), write: writeREST,
		writeError: writeQueryError},
	"s3":      {read: readREST(s3Routes), write: writeREST, writeError: writeS3Error},
	"bedrock": {read: readREST(bedrockRoutes), write: writeREST, writeError: writeRESTJSONError},
	"eks":     {read: readREST(eksRoutes), write: writeREST, writeError: writeRESTJSONError},
}

// readQuery reads a call of the EC2 or the AWS query protocol: a form with its Action.
func readQuery(service string, r *http.Request) (*request, error) {
	if err := r.ParseForm(); err != nil {
		return nil, fmt.Errorf("read the form of the call: %w", err)
	}
	params := r.PostForm
	action := params.Get("Action")
	if action == "" {
		return nil, fmt.Errorf("the call of %s names no Action", service)
	}
	params.Del("Action")
	params.Del("Version")
	return &request{Operation: service + " " + action, Params: params}, nil
}

// readJSON reads a call of AWS JSON: the operation in X-Amz-Target and a JSON body.
func readJSON(service string, r *http.Request) (*request, error) {
	target := r.Header.Get("X-Amz-Target")
	_, operation, found := strings.Cut(target, ".")
	if !found {
		return nil, fmt.Errorf("the call of %s has no operation in X-Amz-Target", service)
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, fmt.Errorf("read the body of the call: %w", err)
	}
	body := map[string]any{}
	if len(data) > 0 {
		if err := json.Unmarshal(data, &body); err != nil {
			return nil, fmt.Errorf("decode the body of the call: %w", err)
		}
	}
	return &request{Operation: service + " " + operation, Params: flatten(body),
		body: body}, nil
}

// writeXML writes an answer of the EC2 or the AWS query protocol. Its type names the root
// element and the paths of its fields.
func writeXML(w http.ResponseWriter, out any) {
	data, err := xml.Marshal(out)
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "encode the answer: "+err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/xml")
	_, _ = w.Write(append([]byte(xml.Header), data...))
}

func writeJSON(w http.ResponseWriter, out any) {
	data, err := json.Marshal(out)
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "encode the answer: "+err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/x-amz-json-1.1")
	_, _ = w.Write(data)
}

// writeEC2Error writes a refusal of the EC2 query protocol.
func writeEC2Error(w http.ResponseWriter, err *Error) {
	w.Header().Set("Content-Type", "text/xml")
	w.WriteHeader(err.status())
	fmt.Fprintf(w, "<Response><Errors><Error><Code>%s</Code><Message>%s</Message></Error>"+
		"</Errors><RequestID>fixture</RequestID></Response>", escape(err.Code),
		escape(err.Message))
}

// writeQueryError writes a refusal of the AWS query protocol.
func writeQueryError(w http.ResponseWriter, err *Error) {
	w.Header().Set("Content-Type", "text/xml")
	w.WriteHeader(err.status())
	fmt.Fprintf(w, "<ErrorResponse><Error><Type>Sender</Type><Code>%s</Code>"+
		"<Message>%s</Message></Error><RequestId>fixture</RequestId></ErrorResponse>",
		escape(err.Code), escape(err.Message))
}

// writeJSONError writes a refusal of AWS JSON.
func writeJSONError(w http.ResponseWriter, err *Error) {
	w.Header().Set("Content-Type", "application/x-amz-json-1.1")
	w.Header().Set("X-Amzn-ErrorType", err.Code)
	w.WriteHeader(err.status())
	data, _ := json.Marshal(map[string]string{"__type": err.Code, "message": err.Message})
	_, _ = w.Write(data)
}

func escape(text string) string {
	var out strings.Builder
	_ = xml.EscapeText(&out, []byte(text))
	return out.String()
}

// list returns the items of a list of the query protocols, such as SubnetId.1 and
// SubnetId.2, or ActionNames.member.1.
func list(params url.Values, name string) []string {
	items := []string{}
	for index := 1; ; index++ {
		value, found := params[name+"."+strconv.Itoa(index)]
		if !found {
			return items
		}
		items = append(items, value...)
	}
}

// filters returns the filters of an EC2 call by name: Filter.N.Name and Filter.N.Value.M.
func filters(params url.Values) map[string][]string {
	found := map[string][]string{}
	for index := 1; ; index++ {
		prefix := "Filter." + strconv.Itoa(index)
		name := params.Get(prefix + ".Name")
		if name == "" {
			return found
		}
		found[name] = append(found[name], list(params, prefix+".Value")...)
	}
}

// checkFilters refuses a filter that a handler does not apply, so that a caller that
// depends on one fails here rather than in an account.
func checkFilters(given map[string][]string, known ...string) error {
	for name := range given {
		if !matchesAny(name, known) {
			return &Error{Code: "InvalidParameterValue", Message: "the stand-in does not " +
				"apply the filter " + name}
		}
	}
	return nil
}

// matchesAny reports whether a filter name is one of known, where a known name that ends
// with ":" stands for each name with that start, such as "tag:".
func matchesAny(name string, known []string) bool {
	for _, one := range known {
		if name == one || (strings.HasSuffix(one, ":") && strings.HasPrefix(name, one)) {
			return true
		}
	}
	return false
}

// pass reports whether a value passes a filter: no filter, or one of its values.
func pass(given map[string][]string, name, value string) bool {
	values, found := given[name]
	if !found {
		return true
	}
	for _, one := range values {
		if one == value || (strings.HasSuffix(one, "*") && strings.HasPrefix(value,
			strings.TrimSuffix(one, "*"))) {
			return true
		}
	}
	return false
}

// page returns one page of a list and the token of the next page, or "" after the last.
// The token is the index of the first item of the next page.
func page[T any](items []T, token string, size int) ([]T, string, error) {
	start := 0
	if token != "" {
		var err error
		if start, err = strconv.Atoi(token); err != nil || start < 0 || start > len(items) {
			return nil, "", &Error{Code: "InvalidNextToken", Message: "the token " + token +
				" is not valid"}
		}
	}
	end := min(start+size, len(items))
	next := ""
	if end < len(items) {
		next = strconv.Itoa(end)
	}
	return items[start:end], next, nil
}

// inRegion reports whether a resource of a region is in the region of a call. A resource
// without a region is in each one.
func inRegion(resource, call string) bool { return resource == "" || resource == call }
