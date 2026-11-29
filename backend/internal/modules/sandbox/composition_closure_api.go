package sandbox

import "chaimir/internal/contracts"

// BuildImageClosure uses the same frozen-workload projection as platform composition compilation.
func BuildImageClosure(snapshot contracts.SandboxCompositionSnapshot) ([]contracts.ImageClosureItem, error) {
	return imageClosureForSnapshot(snapshot)
}
