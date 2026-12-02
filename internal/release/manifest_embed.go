//go:build release

package release

import _ "embed"

//go:embed release.json
var manifestFile []byte

func init() { embedded = manifestFile }
