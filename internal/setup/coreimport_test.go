package setup

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/ebs"
	"github.com/aws/aws-sdk-go-v2/service/ec2"

	"github.com/statik/site-reliability-clanker/internal/release"
)

// fakeVolumes stands in for the EBS direct APIs and the image calls of EC2 on one HTTP
// server, at the level of the wire: the clients of the SDK send it what they send AWS. It
// checks the checksum of each block and of each snapshot as EBS does. With state, it also
// writes the files of the fixture account (images and snapshots), so that a later
// DescribeImages of the fixture account finds the image.
type fakeVolumes struct {
	t      *testing.T
	server *httptest.Server
	state  string
	// account is the address of the stand-in of the account (awstest), which answers the
	// other calls of EC2.
	account string

	mu        sync.Mutex
	calls     []string
	number    int
	snapshots map[string]*fakeSnapshot
	images    map[string]ec2Form
	// failBlock makes PutSnapshotBlock of this index fail; -1 is none. pending makes
	// DeleteSnapshot answer that the upload is still pending.
	failBlock int32
	pending   bool
}

// ec2Form is the form of a call of EC2.
type ec2Form = map[string][]string

type fakeSnapshot struct {
	size   int64
	tags   map[string]string
	blocks map[int32][]byte
	status string
}

func newFakeVolumes(t *testing.T) *fakeVolumes {
	t.Helper()
	f := &fakeVolumes{t: t, snapshots: map[string]*fakeSnapshot{}, images: map[string]ec2Form{},
		failBlock: -1}
	f.server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	return f
}

// clients returns an import that calls the stand-in.
func (f *fakeVolumes) clients() imageImport {
	keys := credentials.NewStaticCredentialsProvider("fixture", "fixture", "")
	return imageImport{
		ebs: ebs.New(ebs.Options{Region: "us-west-2", Credentials: keys,
			BaseEndpoint: aws.String(f.server.URL)}),
		ec2: ec2.New(ec2.Options{Region: "us-west-2", Credentials: keys,
			BaseEndpoint: aws.String(f.server.URL)}),
		poll: func(_ context.Context, tries int, check func() (bool, error)) (bool, error) {
			for range tries {
				if done, err := check(); err != nil || done {
					return done, err
				}
			}
			return false, nil
		},
		fail: func(err error) error { return err },
	}
}

// called returns the operations that the stand-in got, in order.
func (f *fakeVolumes) called() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// count returns how often the stand-in got an operation.
func (f *fakeVolumes) count(operation string) int {
	count := 0
	for _, call := range f.called() {
		if strings.HasPrefix(call, operation+" ") {
			count++
		}
	}
	return count
}

func (f *fakeVolumes) record(call string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
}

func (f *fakeVolumes) serve(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/snapshots":
		f.startSnapshot(w, r)
	case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/snapshots/"):
		f.putBlock(w, r)
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/snapshots/completion/"):
		f.completeSnapshot(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/":
		f.ec2(w, r)
	default:
		http.Error(w, "the stand-in has no "+r.Method+" "+r.URL.Path, http.StatusNotFound)
	}
}

func ebsError(w http.ResponseWriter, code, message string) {
	w.Header().Set("X-Amzn-ErrorType", code)
	w.WriteHeader(http.StatusBadRequest)
	fmt.Fprintf(w, `{"message":%q}`, message)
}

func (f *fakeVolumes) startSnapshot(w http.ResponseWriter, r *http.Request) {
	var in struct {
		VolumeSize int64
		Tags       []struct{ Key, Value string }
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		ebsError(w, "ValidationException", err.Error())
		return
	}
	f.mu.Lock()
	f.number++
	id := fmt.Sprintf("snap-0eb5%08d", f.number)
	snapshot := &fakeSnapshot{size: in.VolumeSize, tags: map[string]string{},
		blocks: map[int32][]byte{}, status: "pending"}
	for _, tag := range in.Tags {
		snapshot.tags[tag.Key] = tag.Value
	}
	f.snapshots[id] = snapshot
	f.calls = append(f.calls, "StartSnapshot "+strconv.FormatInt(in.VolumeSize, 10))
	f.mu.Unlock()
	f.appendState("snapshots", id+" "+snapshot.tags["Name"]+" tagged")
	w.WriteHeader(http.StatusCreated)
	fmt.Fprintf(w, `{"SnapshotId":%q,"Status":"pending","BlockSize":%d,"VolumeSize":%d}`, id,
		snapshotBlock, in.VolumeSize)
}

func (f *fakeVolumes) putBlock(w http.ResponseWriter, r *http.Request) {
	snapshotID, index, data, problem := readBlock(r)
	if problem != "" {
		ebsError(w, "ValidationException", problem)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "PutSnapshotBlock "+strconv.Itoa(int(index)))
	snapshot := f.snapshots[snapshotID]
	if snapshot == nil || snapshot.status != "pending" || index == f.failBlock {
		ebsError(w, "ValidationException", "the stand-in refuses block "+
			strconv.Itoa(int(index)))
		return
	}
	snapshot.blocks[index] = data
	w.Header().Set("X-Amz-Checksum", r.Header.Get("X-Amz-Checksum"))
	w.Header().Set("X-Amz-Checksum-Algorithm", "SHA256")
	w.WriteHeader(http.StatusCreated)
}

func (f *fakeVolumes) completeSnapshot(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/snapshots/completion/")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "CompleteSnapshot "+r.Header.Get("X-Amz-Changedblockscount"))
	snapshot := f.snapshots[id]
	if snapshot == nil {
		ebsError(w, "ResourceNotFoundException", "no snapshot "+id)
		return
	}
	hash := sha256.New()
	for _, index := range slices.Sorted(maps.Keys(snapshot.blocks)) {
		sum := sha256.Sum256(snapshot.blocks[index])
		hash.Write(sum[:])
	}
	if r.Header.Get("X-Amz-Changedblockscount") != strconv.Itoa(len(snapshot.blocks)) ||
		r.Header.Get("X-Amz-Checksum") != base64.StdEncoding.EncodeToString(hash.Sum(nil)) ||
		r.Header.Get("X-Amz-Checksum-Aggregation-Method") != "LINEAR" {
		snapshot.status = "error"
		ebsError(w, "ValidationException", "the checksum of the snapshot does not match")
		return
	}
	snapshot.status = "completed"
	w.WriteHeader(http.StatusAccepted)
	fmt.Fprint(w, `{"Status":"completed"}`)
}

func ec2Error(w http.ResponseWriter, code string) {
	w.WriteHeader(http.StatusBadRequest)
	fmt.Fprintf(w, `<Response><Errors><Error><Code>%s</Code><Message>the stand-in says %s`+
		`</Message></Error></Errors><RequestID>1</RequestID></Response>`, code, code)
}

func (f *fakeVolumes) ec2(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	form, parseErr := url.ParseQuery(string(body))
	if err != nil || parseErr != nil {
		ec2Error(w, "InvalidParameterValue")
		return
	}
	// The stand-in of the account answers a list of snapshots by a filter, such as the
	// lists of the proof of the removal.
	switch action := form.Get("Action"); {
	case action == "DeleteSnapshot" || action == "RegisterImage":
	case action == "DescribeSnapshots" && form.Get("SnapshotId.1") != "":
	default:
		f.otherEC2(w, r, body)
		return
	}
	f.record(form.Get("Action") + " " + form.Get("SnapshotId.1") + form.Get("SnapshotId") +
		form.Get("Name"))
	switch form.Get("Action") {
	case "DescribeSnapshots":
		f.describeSnapshot(w, form.Get("SnapshotId.1"))
	case "DeleteSnapshot":
		f.deleteSnapshot(w, form.Get("SnapshotId"))
	default:
		f.registerImage(w, form)
	}
}

// otherEC2 sends a call of EC2 that the stand-in does not answer to the stand-in of the
// account (awstest) when there is one.
func (f *fakeVolumes) otherEC2(w http.ResponseWriter, r *http.Request, body []byte) {
	if f.account == "" {
		ec2Error(w, "InvalidAction")
		return
	}
	target, err := url.Parse(f.account)
	if err != nil {
		f.t.Error(err)
		return
	}
	r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	httputil.NewSingleHostReverseProxy(target).ServeHTTP(w, r)
}

func (f *fakeVolumes) describeSnapshot(w http.ResponseWriter, id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	snapshot := f.snapshots[id]
	if snapshot == nil {
		ec2Error(w, "InvalidSnapshot.NotFound")
		return
	}
	fmt.Fprintf(w, `<DescribeSnapshotsResponse><requestId>1</requestId><snapshotSet><item>`+
		`<snapshotId>%s</snapshotId><status>%s</status></item></snapshotSet>`+
		`</DescribeSnapshotsResponse>`, id, snapshot.status)
}

func (f *fakeVolumes) deleteSnapshot(w http.ResponseWriter, id string) {
	inUse := f.inUse(id)
	f.mu.Lock()
	snapshot, pending := f.snapshots[id], f.pending
	if snapshot != nil && !pending && !inUse {
		delete(f.snapshots, id)
	}
	f.mu.Unlock()
	switch {
	case snapshot == nil:
		ec2Error(w, "InvalidSnapshot.NotFound")
	case pending:
		ec2Error(w, "IncorrectState")
	case inUse:
		ec2Error(w, "InvalidSnapshot.InUse")
	default:
		f.removeState("snapshots", id)
		fmt.Fprint(w, `<DeleteSnapshotResponse><requestId>1</requestId><return>true</return>`+
			`</DeleteSnapshotResponse>`)
	}
}

// inUse reports whether an image uses a snapshot: an image of the state of the fixture
// account, which deregisters images, or else one that this stand-in registered.
func (f *fakeVolumes) inUse(id string) bool {
	if f.state != "" {
		data, err := os.ReadFile(filepath.Join(f.state, "images"))
		if err != nil && !os.IsNotExist(err) {
			f.t.Error(err)
		}
		return slices.ContainsFunc(strings.Split(string(data), "\n"), func(line string) bool {
			fields := strings.Fields(line)
			return len(fields) > 1 && fields[1] == id
		})
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.ContainsFunc(slices.Collect(maps.Values(f.images)), func(form ec2Form) bool {
		return first(form, "BlockDeviceMapping.1.Ebs.SnapshotId") == id
	})
}

func (f *fakeVolumes) registerImage(w http.ResponseWriter, form ec2Form) {
	snapshotID := first(form, "BlockDeviceMapping.1.Ebs.SnapshotId")
	f.mu.Lock()
	snapshot := f.snapshots[snapshotID]
	if snapshot == nil || snapshot.status != "completed" {
		f.mu.Unlock()
		ec2Error(w, "InvalidSnapshot.NotFound")
		return
	}
	f.number++
	id := fmt.Sprintf("ami-0eb5%08d", f.number)
	f.images[id] = form
	f.mu.Unlock()
	f.appendState("images", id+" "+snapshotID+" "+snapshot.tags["Name"]+" tagged")
	fmt.Fprintf(w, `<RegisterImageResponse><requestId>1</requestId><imageId>%s</imageId>`+
		`</RegisterImageResponse>`, id)
}

func first(form ec2Form, key string) string {
	if values := form[key]; len(values) > 0 {
		return values[0]
	}
	return ""
}

// imageTagsOf returns the tags of the registration of an image.
func imageTagsOf(form ec2Form) map[string]string {
	tags := map[string]string{}
	for n := 1; first(form, "TagSpecification.1.Tag."+strconv.Itoa(n)+".Key") != ""; n++ {
		prefix := "TagSpecification.1.Tag." + strconv.Itoa(n)
		tags[first(form, prefix+".Key")] = first(form, prefix+".Value")
	}
	return tags
}

func (f *fakeVolumes) appendState(name, line string) {
	if f.state == "" {
		return
	}
	file, err := os.OpenFile(filepath.Join(f.state, name), os.O_APPEND|os.O_CREATE|os.O_WRONLY,
		0o600)
	if err == nil {
		_, err = fmt.Fprintln(file, line)
		err = errors.Join(err, file.Close())
	}
	if err != nil {
		f.t.Error(err)
	}
}

func (f *fakeVolumes) removeState(name, id string) {
	if f.state == "" {
		return
	}
	path := filepath.Join(f.state, name)
	data, err := os.ReadFile(path)
	if err != nil {
		f.t.Error(err)
		return
	}
	kept := []string{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if !strings.HasPrefix(line, id+" ") {
			kept = append(kept, line)
		}
	}
	if err := os.WriteFile(path, []byte(strings.Join(kept, "\n")+"\n"), 0o600); err != nil {
		f.t.Error(err)
	}
}

// disk returns what a snapshot holds: its blocks, with zeros where no block was written,
// cut to size.
func (f *fakeVolumes) disk(id string, size int64) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	snapshot := f.snapshots[id]
	if snapshot == nil {
		return nil
	}
	disk := make([]byte, (size+snapshotBlock-1)/snapshotBlock*snapshotBlock)
	for index, block := range snapshot.blocks {
		copy(disk[int(index)*snapshotBlock:], block)
	}
	return disk[:size]
}

// testDisk is a raw disk image of three and a half blocks whose second block is all zeros.
func testDisk() []byte {
	disk := make([]byte, 3*snapshotBlock+snapshotBlock/2)
	for i := range disk {
		if i/snapshotBlock != 1 {
			disk[i] = byte(i % 251)
		}
	}
	return disk
}

// gzipped returns the asset of a disk and its entry in a manifest.
// The asset is not compressed, so two disks of one size give assets of one size, which
// only their SHA-256 tells apart.
func gzipped(t *testing.T, disk []byte) ([]byte, release.CoreImage) {
	t.Helper()
	var asset bytes.Buffer
	writer, err := gzip.NewWriterLevel(&asset, gzip.NoCompression)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write(disk); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(asset.Bytes())
	return asset.Bytes(), release.CoreImage{SHA256: hex.EncodeToString(sum[:]),
		Size: int64(asset.Len()), DiskSize: int64(len(disk)), Nanos: release.Nanos}
}

var testImageTags = map[string]string{"Name": "clanker-test-env-v0-5-0",
	"clanker_env": "test-env", "example:owner": "someone"}

func TestTheDiskImageOfAReleaseBecomesASnapshotAndAnImage(t *testing.T) {
	f := newFakeVolumes(t)
	images := f.clients()
	disk := testDisk()
	asset, want := gzipped(t, disk)
	ctx := context.Background()
	snapshot, err := images.start(ctx, want.DiskSize, testImageTags)
	if err != nil {
		t.Fatal(err)
	}
	if err := images.write(ctx, snapshot, bytes.NewReader(asset), want); err != nil {
		t.Fatal(err)
	}
	checkSame(t, "the snapshot holds the disk image", bytes.Equal(f.disk(snapshot,
		want.DiskSize), disk), true)
	id, err := images.register(ctx, "clanker-test-env-v0-5-0", snapshot, testImageTags)
	if err != nil {
		t.Fatal(err)
	}
	calls := strings.Join(f.called(), "\n")
	checkText(t, "the calls", calls, "StartSnapshot 1\n", "PutSnapshotBlock 0",
		"PutSnapshotBlock 2", "PutSnapshotBlock 3", "CompleteSnapshot 3\n")
	checkSame(t, "a write of the block of zeros", strings.Contains(calls, "PutSnapshotBlock 1"),
		false)
	f.mu.Lock()
	form, tags := f.images[id], f.snapshots[snapshot].tags
	f.mu.Unlock()
	checkRegistration(t, form, snapshot)
	checkSame(t, "the tags of the snapshot", maps.Equal(tags, testImageTags), true)
	checkSame(t, "the tags of the image", maps.Equal(imageTagsOf(form), testImageTags), true)
}

// checkRegistration checks that an image is registered as ops registers one, with a root
// volume of gp3 where ops gives gp2.
func checkRegistration(t *testing.T, form ec2Form, snapshot string) {
	t.Helper()
	want := map[string]string{"Architecture": "arm64", "RootDeviceName": "/dev/sda1",
		"VirtualizationType": "hvm", "EnaSupport": "true",
		"BlockDeviceMapping.1.DeviceName":              "/dev/sda1",
		"BlockDeviceMapping.1.Ebs.SnapshotId":          snapshot,
		"BlockDeviceMapping.1.Ebs.VolumeType":          "gp3",
		"BlockDeviceMapping.1.Ebs.DeleteOnTermination": "true",
		"TagSpecification.1.ResourceType":              "image"}
	for key, value := range want {
		if got := first(form, key); got != value {
			t.Errorf("RegisterImage %s = %q, want %q", key, got, value)
		}
	}
	if !strings.HasPrefix(first(form, "Name"), "clanker-test-env-v0-5-0-") {
		t.Errorf("the image has the name %q", first(form, "Name"))
	}
}

func TestAnUploadThatIsNotTheAssetOfTheReleaseIsNotCompleted(t *testing.T) {
	disk := testDisk()
	asset, want := gzipped(t, disk)
	changed := slices.Clone(disk)
	changed[0]++
	other, _ := gzipped(t, changed)
	smaller, wantSmaller := want, want
	smaller.DiskSize--
	wantSmaller.DiskSize++
	cases := map[string]struct {
		asset []byte
		want  release.CoreImage
		error string
	}{
		"another disk":      {other, want, "it is not the asset of the release"},
		"a longer download": {append(slices.Clone(asset), 0), want, "larger than the"},
		"not gzip":          {disk, want, "not a gzip file"},
		"a cut download":    {asset[:len(asset)/2], want, "read the disk image"},
		"a larger disk":     {asset, smaller, "larger than the 1835007 bytes"},
		"a smaller disk":    {asset, wantSmaller, "has 1835008 bytes, and the release manifest"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFakeVolumes(t)
			images := f.clients()
			snapshot, err := images.start(context.Background(), c.want.DiskSize, testImageTags)
			if err != nil {
				t.Fatal(err)
			}
			err = images.write(context.Background(), snapshot, bytes.NewReader(c.asset), c.want)
			if err == nil || !strings.Contains(err.Error(), c.error) {
				t.Fatalf("error = %v, want one with %q", err, c.error)
			}
			if f.count("CompleteSnapshot") != 0 {
				t.Errorf("the snapshot of a refused download was completed: %q", f.called())
			}
		})
	}
}

func TestAFailedBlockStopsTheUpload(t *testing.T) {
	f := newFakeVolumes(t)
	f.failBlock = 2
	images := f.clients()
	asset, want := gzipped(t, testDisk())
	snapshot, err := images.start(context.Background(), want.DiskSize, testImageTags)
	if err != nil {
		t.Fatal(err)
	}
	err = images.write(context.Background(), snapshot, bytes.NewReader(asset), want)
	if err == nil || !strings.Contains(err.Error(), "write block 2 of the snapshot "+snapshot) {
		t.Fatalf("error = %v, want the failed block", err)
	}
	if f.count("CompleteSnapshot") != 0 {
		t.Errorf("a snapshot with a failed block was completed: %q", f.called())
	}
}

func TestDeleteSnapshotKeepsAPendingUpload(t *testing.T) {
	f := newFakeVolumes(t)
	images := f.clients()
	snapshot, err := images.start(context.Background(), 1, testImageTags)
	if err != nil {
		t.Fatal(err)
	}
	f.pending = true
	refusal, err := images.deleteSnapshot(context.Background(), snapshot)
	if err != nil || !strings.Contains(refusal, "IncorrectState, the stand-in says") {
		t.Fatalf("a pending snapshot: refusal %q, %v", refusal, err)
	}
	f.pending = false
	for range 2 {
		if refusal, err := images.deleteSnapshot(context.Background(), snapshot); refusal != "" ||
			err != nil {
			t.Fatalf("refusal %q, %v; a snapshot that is gone counts as deleted", refusal, err)
		}
	}
	f.server.Close()
	if _, err := images.deleteSnapshot(context.Background(), snapshot); err == nil {
		t.Fatal("a call that did not reach AWS counts as an answer")
	}
}

// checkSame fails the test when got is not want.
func checkSame[T comparable](t *testing.T, what string, got, want T) {
	t.Helper()
	if got != want {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

// held returns the number of snapshots that the stand-in holds.
func (f *fakeVolumes) held() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.snapshots)
}

// readBlock reads a call of PutSnapshotBlock: the snapshot, the index and the data of the
// block, or the problem that EBS would answer.
func readBlock(r *http.Request) (string, int32, []byte, string) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/snapshots/"), "/")
	index, err := strconv.Atoi(parts[len(parts)-1])
	if len(parts) != 3 || parts[1] != "blocks" || err != nil {
		return "", 0, nil, "not a block: " + r.URL.Path
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return "", 0, nil, err.Error()
	}
	return parts[0], int32(index), data, checkBlock(r.Header, data)
}

// checkBlock checks the length and the checksum of a block as EBS does.
func checkBlock(header http.Header, data []byte) string {
	sum := sha256.Sum256(data)
	switch {
	case len(data) != snapshotBlock || header.Get("X-Amz-Data-Length") != strconv.Itoa(
		snapshotBlock):
		return "a block has 524288 bytes"
	case header.Get("X-Amz-Checksum") != base64.StdEncoding.EncodeToString(sum[:]) ||
		header.Get("X-Amz-Checksum-Algorithm") != "SHA256":
		return "the checksum of the block does not match"
	}
	return ""
}
