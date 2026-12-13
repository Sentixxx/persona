package nodesign

import (
	"runtime"
	"testing"
)

func TestFromFileOffMac(t *testing.T) {
	if runtime.GOOS != "darwin" {
		if signer, err := FromFile("personad"); signer != nil || err != nil {
			t.Fatalf("FromFile off a Mac: %v %v", signer, err)
		}
	}
}
