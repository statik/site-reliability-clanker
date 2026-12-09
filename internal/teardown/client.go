// Package teardown removes, before a destroy needs them gone, the objects in a cluster that
// are not in the state of a layer (#191): the pods that an application started and that
// still mount the shared claim of its pack, the load balancers that the cloud made for
// Services, and the cloud volumes that a CSI driver made for claims. Without these steps
// the destroy of a claim waits on the pods that mount it, and the destroy of the cluster
// leaves load balancers and volumes in the account.
//
// The package calls the Kubernetes API with net/http: the installer on AWS has no kubectl.
package teardown

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// defaultPoll is the interval of each wait.
const defaultPoll = 2 * time.Second

// errNotFound is the answer 404 of the API.
var errNotFound = errors.New("not found")

// Client reads and deletes objects of the Kubernetes API.
type Client struct {
	server string
	http   *http.Client
	token  func(context.Context) (string, error)
	// Poll is the interval of each wait.
	Poll time.Duration
}

// NewClient returns a client of the API server at server. caPEM is the certificate of the
// authority of the cluster. cert is the client certificate, or nil. token returns the bearer
// token of each request, or is nil.
func NewClient(server string, caPEM []byte, cert *tls.Certificate,
	token func(context.Context) (string, error)) (*Client, error) {
	if !strings.HasPrefix(server, "https://") {
		return nil, fmt.Errorf("the API server %q is not an https URL", server)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("the certificate authority of the API server %s is not PEM",
			server)
	}
	config := &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	if cert != nil {
		config.Certificates = []tls.Certificate{*cert}
	}
	transport := &http.Transport{TLSClientConfig: config, Proxy: http.ProxyFromEnvironment}
	return &Client{server: strings.TrimSuffix(server, "/"), token: token, Poll: defaultPoll,
		http: &http.Client{Transport: transport, Timeout: 30 * time.Second}}, nil
}

// ForEKS returns a client of an EKS cluster: its endpoint, its certificate authority as a
// kubeconfig has it (PEM in base64), and the source of its tokens.
func ForEKS(server, caData string, token func(context.Context) (string, error)) (*Client,
	error) {
	caPEM, err := base64.StdEncoding.DecodeString(caData)
	if err != nil {
		return nil, fmt.Errorf("decode the certificate authority of the EKS cluster at %s: %w",
			server, err)
	}
	return NewClient(server, caPEM, nil, token)
}

// kubeconfig holds the fields of a kubeconfig that FromKubeconfig reads.
type kubeconfig struct {
	CurrentContext string `yaml:"current-context"`
	Contexts       []struct {
		Name    string `yaml:"name"`
		Context struct {
			Cluster string `yaml:"cluster"`
			User    string `yaml:"user"`
		} `yaml:"context"`
	} `yaml:"contexts"`
	Clusters []struct {
		Name    string `yaml:"name"`
		Cluster struct {
			Server string `yaml:"server"`
			CAData string `yaml:"certificate-authority-data"`
		} `yaml:"cluster"`
	} `yaml:"clusters"`
	Users []struct {
		Name string `yaml:"name"`
		User struct {
			Token    string `yaml:"token"`
			CertData string `yaml:"client-certificate-data"`
			KeyData  string `yaml:"client-key-data"`
		} `yaml:"user"`
	} `yaml:"users"`
}

// FromKubeconfig returns a client for the current context of a kubeconfig, in YAML or JSON.
// It reads the forms that the local target writes: the certificate authority as data, and
// a token or a client certificate and key as data.
func FromKubeconfig(data []byte) (*Client, error) {
	var config kubeconfig
	if err := yaml.Unmarshal(data, &config); err != nil {
		return nil, fmt.Errorf("read the kubeconfig: %w", err)
	}
	clusterName, userName, err := config.current()
	if err != nil {
		return nil, err
	}
	for _, cluster := range config.Clusters {
		if cluster.Name != clusterName {
			continue
		}
		caPEM, err := base64.StdEncoding.DecodeString(cluster.Cluster.CAData)
		if err != nil || len(caPEM) == 0 {
			return nil, fmt.Errorf("the cluster %s of the kubeconfig has no "+
				"certificate-authority-data", clusterName)
		}
		cert, token, err := config.credential(userName)
		if err != nil {
			return nil, err
		}
		return NewClient(cluster.Cluster.Server, caPEM, cert, token)
	}
	return nil, fmt.Errorf("the kubeconfig has no cluster %s", clusterName)
}

// current returns the cluster and the user of the current context, or of the only context.
func (k kubeconfig) current() (string, string, error) {
	for _, context := range k.Contexts {
		if context.Name == k.CurrentContext || len(k.Contexts) == 1 {
			return context.Context.Cluster, context.Context.User, nil
		}
	}
	return "", "", fmt.Errorf("the kubeconfig has no context %q", k.CurrentContext)
}

// credential returns the client certificate or the token of a user of the kubeconfig.
func (k kubeconfig) credential(name string) (*tls.Certificate,
	func(context.Context) (string, error), error) {
	for _, user := range k.Users {
		if user.Name != name {
			continue
		}
		if user.User.Token != "" {
			token := user.User.Token
			return nil, func(context.Context) (string, error) { return token, nil }, nil
		}
		cert, err := clientCertificate(name, user.User.CertData, user.User.KeyData)
		return cert, nil, err
	}
	return nil, nil, fmt.Errorf("the kubeconfig has no user %s", name)
}

// clientCertificate reads the client certificate and key of a user of a kubeconfig.
func clientCertificate(name, certData, keyData string) (*tls.Certificate, error) {
	certPEM, certErr := base64.StdEncoding.DecodeString(certData)
	keyPEM, keyErr := base64.StdEncoding.DecodeString(keyData)
	if certErr != nil || keyErr != nil || len(certPEM) == 0 || len(keyPEM) == 0 {
		return nil, fmt.Errorf("the user %s of the kubeconfig has no token and no "+
			"client-certificate-data and client-key-data, the forms that clanker reads", name)
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("read the client certificate of the user %s of the "+
			"kubeconfig: %w", name, err)
	}
	return &cert, nil
}

// deleteOptions lets the garbage collector delete the objects that a deleted object owns
// after the object itself is gone, as kubectl delete does.
var deleteOptions = []byte(`{"kind":"DeleteOptions","apiVersion":"v1",` +
	`"propagationPolicy":"Background"}`)

// get reads the object or the list at path into out. It returns errNotFound for 404.
func (c *Client) get(ctx context.Context, path string, out any) error {
	return c.call(ctx, http.MethodGet, path, out)
}

// remove deletes the object at path. An object that is gone already is no error.
func (c *Client) remove(ctx context.Context, path string) error {
	err := c.call(ctx, http.MethodDelete, path, nil)
	if errors.Is(err, errNotFound) {
		return nil
	}
	return err
}

func (c *Client) call(ctx context.Context, method, path string, out any) error {
	request, err := c.request(ctx, method, path)
	if err != nil {
		return err
	}
	response, err := c.http.Do(request)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		return errNotFound
	}
	if response.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("%s %s: %s%s", method, path, response.Status,
			statusMessage(response.Body))
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(response.Body).Decode(out); err != nil {
		return fmt.Errorf("decode the answer of %s %s: %w", method, path, err)
	}
	return nil
}

// request returns a request with JSON, the token of the client and, for DELETE, the
// options of the deletion.
func (c *Client) request(ctx context.Context, method, path string) (*http.Request, error) {
	var body io.Reader
	if method == http.MethodDelete {
		body = bytes.NewReader(deleteOptions)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.server+path, body)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Content-Type", "application/json")
	if c.token == nil {
		return request, nil
	}
	token, err := c.token(ctx)
	if err != nil {
		return nil, fmt.Errorf("get a token for the API server %s: %w", c.server, err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	return request, nil
}

// statusMessage returns ": " and the message of a Status that the API answered, or "".
func statusMessage(body io.Reader) string {
	var status struct {
		Message string `json:"message"`
	}
	if err := json.NewDecoder(io.LimitReader(body, 64<<10)).Decode(&status); err != nil ||
		status.Message == "" {
		return ""
	}
	return ": " + status.Message
}
