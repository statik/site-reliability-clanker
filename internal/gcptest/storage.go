package gcptest

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"regexp"
	"strconv"

	storage "google.golang.org/api/storage/v1"
)

// insertMethod is the method of an upload to Cloud Storage. Each chunk of a resumable upload
// is a call of it too.
const insertMethod = "storage.objects.insert"

// upload is a resumable upload that has started.
type upload struct {
	bucket   string
	metadata storage.Object
	data     []byte
}

// contentRange is the Content-Range of a chunk: its first byte, and the size of the object
// when the chunk is the last one.
var contentRange = regexp.MustCompile(`^bytes (?:(\d+)-\d+|\*)/(\d+|\*)$`)

// upload answers an upload: a multipart upload, the start of a resumable upload, or a chunk
// of a resumable upload, which names its upload with upload_id.
func (p *Project) upload(w http.ResponseWriter, r *http.Request) {
	if id := r.URL.Query().Get("upload_id"); id != "" {
		p.answer(insertMethod, func(r *http.Request, body []byte) (any, error) {
			return p.chunk(w, r, id, body)
		})(w, r)
		return
	}
	switch r.URL.Query().Get("uploadType") {
	case "multipart":
		p.answer(insertMethod, p.multipart)(w, r)
	case "resumable":
		p.answer(insertMethod, func(r *http.Request, body []byte) (any, error) {
			return p.startUpload(w, r, body)
		})(w, r)
	default:
		writeError(w, Error{Reason: "invalid", Message: "gcptest answers the uploadType " +
			"multipart and resumable only"})
	}
}

// multipart stores the object of a multipart upload: its metadata, then its content.
func (p *Project) multipart(r *http.Request, body []byte) (any, error) {
	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return nil, Error{Reason: "invalid", Message: "the upload is not multipart: " +
			err.Error()}
	}
	parts := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	var metadata storage.Object
	part, err := parts.NextPart()
	if err == nil {
		err = json.NewDecoder(part).Decode(&metadata)
	}
	var content []byte
	if err == nil {
		if part, err = parts.NextPart(); err == nil {
			content, err = io.ReadAll(part)
		}
	}
	if err != nil {
		return nil, Error{Reason: "invalid", Message: "read the multipart upload: " +
			err.Error()}
	}
	return p.store(r.PathValue("bucket"), metadata, content)
}

// startUpload starts a resumable upload and answers with its address in Location.
func (p *Project) startUpload(w http.ResponseWriter, r *http.Request, body []byte) (any,
	error) {
	var metadata storage.Object
	if err := json.Unmarshal(body, &metadata); err != nil {
		return nil, Error{Reason: "invalid", Message: "read the metadata of the upload: " +
			err.Error()}
	}
	if err := p.checkBucket(r.PathValue("bucket")); err != nil {
		return nil, err
	}
	p.serial++
	id := strconv.Itoa(p.serial)
	p.uploads[id] = &upload{bucket: r.PathValue("bucket"), metadata: metadata}
	w.Header().Set("Location", fmt.Sprintf("%s/upload/storage/v1/b/%s/o?uploadType=resumable"+
		"&upload_id=%s", p.server.URL, r.PathValue("bucket"), id))
	return struct{}{}, nil
}

// chunk adds a chunk to a resumable upload. Before the last chunk it answers as Google does
// for a client that sends X-GUploader-No-308; the last chunk stores the object.
func (p *Project) chunk(w http.ResponseWriter, r *http.Request, id string, body []byte) (any,
	error) {
	session, found := p.uploads[id]
	match := contentRange.FindStringSubmatch(r.Header.Get("Content-Range"))
	if !found || match == nil {
		return nil, Error{Status: http.StatusNotFound, Reason: "notFound",
			Message: "no upload " + id + " or no Content-Range"}
	}
	if match[1] != "" && match[1] != strconv.Itoa(len(session.data)) {
		return nil, Error{Reason: "invalid", Message: fmt.Sprintf("the chunk starts at %s, "+
			"and the upload has %d bytes", match[1], len(session.data))}
	}
	session.data = append(session.data, body...)
	if match[2] == "*" {
		w.Header().Set("X-Http-Status-Code-Override", "308")
		w.Header().Set("Range", fmt.Sprintf("bytes=0-%d", len(session.data)-1))
		return struct{}{}, nil
	}
	delete(p.uploads, id)
	return p.store(session.bucket, session.metadata, session.data)
}

// store keeps an object after it checks its bucket and the CRC32C of its metadata, as Cloud
// Storage does.
func (p *Project) store(bucket string, metadata storage.Object, content []byte) (any, error) {
	if err := p.checkBucket(bucket); err != nil {
		return nil, err
	}
	sum := make([]byte, 4)
	binary.BigEndian.PutUint32(sum, crc32.Checksum(content, crc32.MakeTable(crc32.Castagnoli)))
	crc := base64.StdEncoding.EncodeToString(sum)
	if metadata.Crc32c != "" && metadata.Crc32c != crc {
		return nil, Error{Reason: "invalid", Message: fmt.Sprintf("Provided CRC32C %q doesn't "+
			"match calculated CRC32C %q.", metadata.Crc32c, crc)}
	}
	p.Objects[bucket+"/"+metadata.Name] = content
	return storage.Object{Bucket: bucket, Name: metadata.Name, Crc32c: crc,
		Size: uint64(len(content)), ContentType: metadata.ContentType}, nil
}

func (p *Project) checkBucket(bucket string) error {
	for _, name := range p.Buckets {
		if name == bucket {
			return nil
		}
	}
	return Error{Status: http.StatusNotFound, Reason: "notFound",
		Message: "The specified bucket does not exist."}
}

// getBucket answers a bucket of Buckets, or 404.
func (p *Project) getBucket(r *http.Request, _ []byte) (any, error) {
	bucket := r.PathValue("bucket")
	if err := p.checkBucket(bucket); err != nil {
		return nil, err
	}
	return storage.Bucket{Name: bucket}, nil
}

// getObject answers the metadata of an object. A bucket or an object that does not exist
// gives 404, as Cloud Storage answers.
func (p *Project) getObject(r *http.Request, _ []byte) (any, error) {
	bucket, name := r.PathValue("bucket"), r.PathValue("object")
	if err := p.checkBucket(bucket); err != nil {
		return nil, err
	}
	content, found := p.Objects[bucket+"/"+name]
	if !found {
		return nil, Error{Status: http.StatusNotFound, Reason: "notFound",
			Message: "No such object: " + bucket + "/" + name}
	}
	return storage.Object{Bucket: bucket, Name: name, Size: uint64(len(content))}, nil
}

// deleteObject deletes an object.
func (p *Project) deleteObject(r *http.Request, _ []byte) (any, error) {
	key := r.PathValue("bucket") + "/" + r.PathValue("object")
	if _, found := p.Objects[key]; !found {
		return nil, Error{Status: http.StatusNotFound, Reason: "notFound",
			Message: "No such object: " + key}
	}
	delete(p.Objects, key)
	return nil, nil
}
