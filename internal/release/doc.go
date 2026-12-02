// Package release knows the releases of S.R.C.: it compares versions, asks GitHub for the
// newest release so that the wizard and the dashboard can say when a newer one is out, and
// holds the manifest that a release build carries.
//
// The check of the newest release is one HTTPS request to api.github.com without a token.
// It sends nothing about the person or the installation: only the request and a
// User-Agent with the version of the program. A failed check gives no notice and no error.
package release
