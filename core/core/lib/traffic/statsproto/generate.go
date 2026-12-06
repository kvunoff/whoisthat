package statsproto

// Generate with protoc 36.1 and protoc-gen-go v1.36.12 (the protobuf module
// version in go.mod). The generated file is committed; CI does not run protoc.
//go:generate sh -c "cd ../../.. && protoc -I . --go_out=. --go_opt=paths=source_relative lib/traffic/statsproto/whoisthat_stats.proto"
