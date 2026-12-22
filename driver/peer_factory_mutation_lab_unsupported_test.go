//go:build !linux

package driver

import "testing"

func TestMutationLabProfileNeedsLinux(t *testing.T) {
	root := privateStateRoot(t)
	writeLabProfile(t, root, encodeJSON(t, labProfile(t)))
	assertProfileStopsConstruct(t, root)
}
