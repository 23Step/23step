package otel

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// DecodeTraces parses an OTLP ExportTraceServiceRequest (protobuf or OTLP/JSON)
// using the wire-identical TracesData message so callers do not pull in gRPC stubs.
// Both standard OTLP/JSON lowercase-hex IDs and proto3 base64 IDs are accepted.
func DecodeTraces(body []byte, asJSON bool) ([]*tracepb.ResourceSpans, error) {
	var msg tracepb.TracesData
	if err := unmarshalOTLP(body, asJSON, &msg); err != nil {
		return nil, err
	}
	return msg.GetResourceSpans(), nil
}

// DecodeLogs parses an OTLP ExportLogsServiceRequest (protobuf or OTLP/JSON)
// using the wire-identical LogsData message so callers do not pull in gRPC stubs.
// Both standard OTLP/JSON lowercase-hex IDs and proto3 base64 IDs are accepted.
func DecodeLogs(body []byte, asJSON bool) ([]*logspb.ResourceLogs, error) {
	var msg logspb.LogsData
	if err := unmarshalOTLP(body, asJSON, &msg); err != nil {
		return nil, err
	}
	return msg.GetResourceLogs(), nil
}

// NormalizeOTLPJSON converts standard OTLP/JSON hex-encoded traceId/spanId/parentSpanId
// fields into proto3-JSON base64 so google.golang.org/protobuf/encoding/protojson can
// unmarshal payloads emitted by standard OTel SDKs, OpenLLMetry, OpenInference, and
// OTel collectors alongside legacy base64-encoded payloads.
func NormalizeOTLPJSON(body []byte) []byte {
	var root any
	if err := json.Unmarshal(body, &root); err != nil {
		return body
	}
	if !normalizeIDsInPlace(root) {
		return body
	}
	out, err := json.Marshal(root)
	if err != nil {
		return body
	}
	return out
}

func unmarshalOTLP(body []byte, asJSON bool, msg proto.Message) error {
	if asJSON {
		body = NormalizeOTLPJSON(body)
		return protojson.UnmarshalOptions{DiscardUnknown: true}.Unmarshal(body, msg)
	}
	return proto.Unmarshal(body, msg)
}

func normalizeIDsInPlace(v any) bool {
	changed := false
	switch node := v.(type) {
	case map[string]any:
		for k, val := range node {
			switch k {
			case "traceId", "trace_id":
				if s, ok := val.(string); ok {
					if b64, converted := hexIDToBase64(s, 32); converted {
						node[k] = b64
						changed = true
					}
				}
			case "spanId", "span_id", "parentSpanId", "parent_span_id":
				if s, ok := val.(string); ok {
					if b64, converted := hexIDToBase64(s, 16); converted {
						node[k] = b64
						changed = true
					}
				}
			default:
				if normalizeIDsInPlace(val) {
					changed = true
				}
			}
		}
	case []any:
		for _, item := range node {
			if normalizeIDsInPlace(item) {
				changed = true
			}
		}
	}
	return changed
}

func hexIDToBase64(raw string, wantHexLen int) (string, bool) {
	s := strings.TrimSpace(raw)
	if len(s) != wantHexLen {
		return "", false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return "", false
		}
	}
	b, err := hex.DecodeString(s)
	if err != nil {
		return "", false
	}
	return base64.StdEncoding.EncodeToString(b), true
}
