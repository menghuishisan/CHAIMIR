# Harbor Supply-Chain Bootstrap

Harbor is the external supply-chain control plane. It is not a Chaimir runtime image, a sandbox capability, or a student-selectable component. Keeping its own containers in `images/` would make the formal Harbor digest lock depend on a Harbor instance that is not running yet.

`bootstrap.lock.json` is the single source of truth for the fixed upstream chart, source commits, runtime base, active chart topology, and admission thresholds. The current topology is deliberately closed: ingress exposure and disabled metrics allow exactly eight runtime containers. The chart preparation path must reject a missing, extra, or tag-only component reference.

For `make harbor-up`, stage `harbor-<locked chart version>.tgz` under `.tmp/harbor-bootstrap/chart/` relative to the repository root. The bootstrap entrypoint selects the version from the lock and verifies the local archive against the locked digest and the signed bootstrap evidence before extracting it. The install does not download the chart, and deployment environment files do not configure its source or version.

The bootstrap entrypoint verifies a per-invocation evidence snapshot once. Chart values and node preload use the same verified component list and bundle digest, not a second read of the evidence file. The bundle must pass component Trivy, SBOM, and Cosign checks; each target node checks the digest of its received archive before import. Helm runs only after all target nodes have the expected canonical references. Once Harbor is available, normal Chaimir runtime images resume the ordinary Harbor digest-lock admission pipeline. This bootstrap exception does not permit unscanned images, mutable tags, unsigned archives, or a separate local deployment path.
