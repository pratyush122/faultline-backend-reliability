package schemas

import _ "embed"

// FaultlineV1 is the single source of truth JSON Schema (Draft 2020-12) for v1 configuration files.
//
//go:embed faultline-v1.schema.json
var FaultlineV1 []byte
