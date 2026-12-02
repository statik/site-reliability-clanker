package awstest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"

	"github.com/aws/smithy-go/encoding/cbor"
)

// route is one operation of a REST protocol: its method and the pattern of its path, whose
// named groups become parameters of the call. query is a parameter that the query of the
// call must hold, such as "tagging" for GetBucketTagging of S3.
type route struct {
	method    string
	path      *regexp.Regexp
	query     string
	service   string
	operation string
}

// readREST returns the reader of a REST protocol with its routes. A JSON body adds its
// fields to the parameters.
func readREST(routes []route) func(string, *http.Request) (*request, error) {
	return func(service string, r *http.Request) (*request, error) {
		for _, one := range routes {
			found := one.path.FindStringSubmatch(r.URL.EscapedPath())
			if r.Method != one.method || found == nil ||
				(one.query != "" && !r.URL.Query().Has(one.query)) {
				continue
			}
			params := r.URL.Query()
			for index, name := range one.path.SubexpNames() {
				if name != "" {
					value, err := url.PathUnescape(found[index])
					if err != nil {
						return nil, fmt.Errorf("the path of the call is not valid: %w", err)
					}
					params.Set(name, value)
				}
			}
			body, err := readBody(r)
			if err != nil {
				return nil, err
			}
			for name, values := range flatten(body) {
				params[name] = values
			}
			return &request{Operation: one.service + " " + one.operation, Params: params,
				body: body, head: r.Method == http.MethodHead}, nil
		}
		return nil, fmt.Errorf("the stand-in has no answer for %s %s of %s", r.Method,
			r.URL.Path, service)
	}
}

// readBody decodes a JSON body, or gives an empty one.
func readBody(r *http.Request) (map[string]any, error) {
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
	return body, nil
}

// headers is the answer of a call whose answer has no body, such as HEAD of S3.
type headers map[string]string

// writeREST writes an answer of a REST protocol: headers alone, XML or JSON.
func writeREST(w http.ResponseWriter, out any) {
	switch typed := out.(type) {
	case headers:
		for name, value := range typed {
			w.Header().Set(name, value)
		}
		w.WriteHeader(http.StatusOK)
	case map[string]any:
		data, err := json.Marshal(typed)
		if err != nil {
			writePlain(w, http.StatusInternalServerError, "encode the answer: "+err.Error())
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(data)
	default:
		writeXML(w, out)
	}
}

// writeRESTJSONError writes a refusal of REST-JSON.
func writeRESTJSONError(w http.ResponseWriter, err *Error) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Amzn-Errortype", err.Code)
	w.WriteHeader(err.status())
	data, _ := json.Marshal(map[string]string{"message": err.Message})
	_, _ = w.Write(data)
}

// writeS3Error writes a refusal of S3. An answer to HEAD has no body, so its status and
// headers are all that it says.
func writeS3Error(w http.ResponseWriter, err *Error) {
	for name, value := range err.Header {
		w.Header().Set(name, value)
	}
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(err.status())
	if err.head {
		return
	}
	fmt.Fprintf(w, "<Error><Code>%s</Code><Message>%s</Message><RequestId>fixture</RequestId>"+
		"</Error>", escape(err.Code), escape(err.Message))
}

// readCBOR reads a call of RPC v2 CBOR: the operation at the end of the path and a CBOR
// body.
func readCBOR(service string, r *http.Request) (*request, error) {
	found := cborPath.FindStringSubmatch(r.URL.Path)
	if found == nil {
		return nil, fmt.Errorf("the call of %s has no operation in its path", service)
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, fmt.Errorf("read the body of the call: %w", err)
	}
	body := map[string]any{}
	if len(data) > 0 {
		value, err := cbor.Decode(data)
		if err != nil {
			return nil, fmt.Errorf("decode the body of the call: %w", err)
		}
		if decoded, ok := fromCBOR(value).(map[string]any); ok {
			body = decoded
		}
	}
	return &request{Operation: service + " " + found[1], Params: flatten(body), body: body},
		nil
}

var cborPath = regexp.MustCompile(`^/service/[^/]+/operation/([A-Za-z]+)$`)

// fromCBOR converts a CBOR value into the values of encoding/json.
func fromCBOR(value cbor.Value) any {
	switch typed := value.(type) {
	case cbor.Map:
		out := map[string]any{}
		for key, item := range typed {
			out[key] = fromCBOR(item)
		}
		return out
	case cbor.List:
		out := []any{}
		for _, item := range typed {
			out = append(out, fromCBOR(item))
		}
		return out
	case cbor.String:
		return string(typed)
	case cbor.Uint:
		return strconv.FormatUint(uint64(typed), 10)
	case cbor.Float64:
		return strconv.FormatFloat(float64(typed), 'g', -1, 64)
	case *cbor.Tag:
		return fromCBOR(typed.Value)
	}
	return fmt.Sprint(value)
}

// toCBOR converts an answer of a handler into a CBOR value: maps, lists, strings and
// numbers.
func toCBOR(value any) cbor.Value {
	switch typed := value.(type) {
	case map[string]any:
		out := cbor.Map{}
		for key, item := range typed {
			out[key] = toCBOR(item)
		}
		return out
	case []any:
		out := cbor.List{}
		for _, item := range typed {
			out = append(out, toCBOR(item))
		}
		return out
	case string:
		return cbor.String(typed)
	case float64:
		return cbor.Float64(typed)
	}
	return &cbor.Nil{}
}

func writeCBOR(w http.ResponseWriter, out any) {
	w.Header().Set("Content-Type", "application/cbor")
	w.Header().Set("Smithy-Protocol", "rpc-v2-cbor")
	_, _ = w.Write(cbor.Encode(toCBOR(out)))
}

func writeCBORError(w http.ResponseWriter, err *Error) {
	w.Header().Set("Content-Type", "application/cbor")
	w.Header().Set("Smithy-Protocol", "rpc-v2-cbor")
	w.WriteHeader(err.status())
	_, _ = w.Write(cbor.Encode(cbor.Map{"__type": cbor.String(err.Code),
		"message": cbor.String(err.Message)}))
}
