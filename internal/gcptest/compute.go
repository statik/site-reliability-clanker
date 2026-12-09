package gcptest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	compute "google.golang.org/api/compute/v1"
)

// storageURL starts the address of an object that images.insert reads, as
// https://storage.googleapis.com/<bucket>/<object>.
const storageURL = "https://storage.googleapis.com/"

// imageNamePattern is the form of the name of a resource of Compute Engine.
var imageNamePattern = regexp.MustCompile(`^[a-z]([-a-z0-9]{0,61}[a-z0-9])?$`)

// operation is an operation of Compute Engine that makes an image.
type operation struct {
	state compute.Operation
	// pending is how many waits still answer RUNNING.
	pending int
	// image is the image that the operation makes.
	image *compute.Image
}

// insertImage starts an operation that makes an image from the object of its raw disk. The
// name must be new.
func (p *Project) insertImage(_ *http.Request, body []byte) (any, error) {
	var image compute.Image
	if err := json.Unmarshal(body, &image); err != nil {
		return nil, Error{Reason: "invalid", Message: "read the image: " + err.Error()}
	}
	if !imageNamePattern.MatchString(image.Name) {
		return nil, Error{Reason: "invalid", Message: fmt.Sprintf("Invalid value for field "+
			"'resource.name': '%s'.", image.Name)}
	}
	if _, found := p.Images[image.Name]; found {
		return nil, Error{Status: http.StatusConflict, Reason: "alreadyExists",
			Message: fmt.Sprintf("The resource 'projects/%s/global/images/%s' already exists",
				p.ID, image.Name)}
	}
	p.serial++
	name := "operation-" + strconv.Itoa(p.serial)
	target := fmt.Sprintf("projects/%s/global/images/%s", p.ID, image.Name)
	p.operations[name] = &operation{image: &image, pending: p.Pending,
		state: compute.Operation{Name: name, Status: "RUNNING", OperationType: "insert",
			TargetLink: target, Kind: "compute#operation"}}
	return p.operations[name].state, nil
}

// getImage answers an image.
func (p *Project) getImage(r *http.Request, _ []byte) (any, error) {
	image, found := p.Images[r.PathValue("image")]
	if !found {
		return nil, Error{Status: http.StatusNotFound, Reason: "notFound",
			Message: fmt.Sprintf("The resource 'projects/%s/global/images/%s' was not found",
				p.ID, r.PathValue("image"))}
	}
	return image, nil
}

// waitOperation answers an operation, which ends after the waits of Pending. The end makes
// the image from the object of its raw disk, or fails: with OperationError, or when the
// object is not there.
func (p *Project) waitOperation(r *http.Request, _ []byte) (any, error) {
	op, found := p.operations[r.PathValue("operation")]
	if !found {
		return nil, Error{Status: http.StatusNotFound, Reason: "notFound",
			Message: "The resource '" + r.PathValue("operation") + "' was not found"}
	}
	if op.state.Status == "DONE" {
		return op.state, nil
	}
	if op.pending > 0 {
		op.pending--
		return op.state, nil
	}
	op.state.Status = "DONE"
	if failure := p.imageFailure(op.image); failure.Reason != "" {
		op.state.HttpErrorStatusCode = int64(failure.status())
		op.state.Error = &compute.OperationError{Errors: []*compute.OperationErrorErrors{{
			Code: failure.Reason, Message: failure.Message}}}
		return op.state, nil
	}
	op.image.Status, op.image.Id = "READY", uint64(p.serial)
	op.image.SelfLink = "https://www.googleapis.com/compute/v1/" + op.state.TargetLink
	p.Images[op.image.Name] = op.image
	return op.state, nil
}

// imageFailure is why the import of an image fails: OperationError, or a raw disk that does
// not name an object of the project.
func (p *Project) imageFailure(image *compute.Image) Error {
	if p.OperationError.Reason != "" {
		return p.OperationError
	}
	var source string
	if image.RawDisk != nil {
		source = image.RawDisk.Source
	}
	if _, found := p.Objects[strings.TrimPrefix(source, storageURL)]; !found ||
		!strings.HasPrefix(source, storageURL) {
		return Error{Reason: "INVALID_IMAGE_FILE", Message: fmt.Sprintf("The source %q of "+
			"the raw disk is not an object of the project", source)}
	}
	return Error{}
}
