package wstunnel

import "github.com/VanChung369/egresslab/services/network-agent/internal/transport"

// The fork build pinned in third_party/wstunnel/release.json; release_test.go keeps the version and digests equal.
const pinnedVersion = "11.1.0-egresslab.1"

// jemalloc is built with JEMALLOC_SYS_WITH_LG_PAGE 12 (amd64) and 14 (arm64) and refuses a larger system page.
var artifacts = map[string]transport.Artifact{
	"amd64": {Digest: "5e001e7f677448385be0d65b38fc19b85dea06058d51c768dff308bfd80cbf9c", MaxPageSize: 4 << 10},
	"arm64": {Digest: "f95dd14c06fcaa1531afe42f1fee1b75c2d09bf3444d88d9b1ca5f99a804e65e", MaxPageSize: 16 << 10},
}

func (Adapter) Artifact(arch string) (transport.Artifact, bool) {
	artifact, ok := artifacts[arch]
	return artifact, ok
}
