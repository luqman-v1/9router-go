package audit

import (
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ---- OTLP/JSON encoding -----------------------------------------------------
//
// The structs below are the subset of the OTLP logs data model emitted here,
// in the protobuf JSON mapping OTLP/HTTP uses: lowerCamelCase field names,
// 64-bit integers as decimal strings, trace/span ids as hex.

type otlpLogsData struct {
	ResourceLogs []otlpResourceLogs `json:"resourceLogs"`
}
type otlpResourceLogs struct {
	Resource  otlpResource    `json:"resource"`
	ScopeLogs []otlpScopeLogs `json:"scopeLogs"`
}
type otlpResource struct {
	Attributes []otlpKeyValue `json:"attributes"`
}
type otlpScopeLogs struct {
	Scope      otlpScope       `json:"scope"`
	LogRecords []otlpLogRecord `json:"logRecords"`
}
type otlpScope struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}
type otlpLogRecord struct {
	TimeUnixNano         string         `json:"timeUnixNano"`
	ObservedTimeUnixNano string         `json:"observedTimeUnixNano"`
	SeverityNumber       int            `json:"severityNumber"`
	SeverityText         string         `json:"severityText"`
	EventName            string         `json:"eventName"`
	Body                 otlpAnyValue   `json:"body"`
	Attributes           []otlpKeyValue `json:"attributes"`
	TraceID              string         `json:"traceId,omitempty"`
	SpanID               string         `json:"spanId,omitempty"`
}
type otlpKeyValue struct {
	Key   string       `json:"key"`
	Value otlpAnyValue `json:"value"`
}
type otlpAnyValue struct {
	StringValue *string  `json:"stringValue,omitempty"`
	IntValue    *string  `json:"intValue,omitempty"`
	BoolValue   *bool    `json:"boolValue,omitempty"`
	DoubleValue *float64 `json:"doubleValue,omitempty"`
}

func strVal(s string) otlpAnyValue { return otlpAnyValue{StringValue: &s} }
func intVal(n int64) otlpAnyValue {
	s := strconv.FormatInt(n, 10)
	return otlpAnyValue{IntValue: &s}
}
func stringAttrs(m map[string]string) []otlpKeyValue {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]otlpKeyValue, 0, len(keys))
	for _, k := range keys {
		out = append(out, otlpKeyValue{Key: k, Value: strVal(m[k])})
	}
	return out
}
func severityNumber(text string) int {
	switch text {
	case SeverityWarn:
		return 13
	case SeverityError:
		return 17
	default:
		return 9
	}
}

func (e *OTLPExporter) encode(batch []Entry) ([]byte, error) {
	observed := strconv.FormatInt(time.Now().UnixNano(), 10)
	records := make([]otlpLogRecord, 0, len(batch))
	for i := range batch {
		records = append(records, logRecord(batch[i], observed))
	}
	return json.Marshal(otlpLogsData{ResourceLogs: []otlpResourceLogs{{
		Resource:  e.resource,
		ScopeLogs: []otlpScopeLogs{{Scope: e.scope, LogRecords: records}},
	}}})
}

// logRecord maps an audit row onto an OTLP log record. Attribute names use
// OpenTelemetry semantic conventions where one exists (user.id,
// client.address, http.request.method, http.route, ...) and the
// keirouter.audit.* namespace otherwise.
func logRecord(en Entry, observedUnixNano string) otlpLogRecord {
	eventName := EventNamePrefix + en.Action
	attrs := make([]otlpKeyValue, 0, 20)
	add := func(k, v string) {
		if v != "" {
			attrs = append(attrs, otlpKeyValue{Key: k, Value: strVal(v)})
		}
	}
	add("event.name", eventName)
	add("log.record.uid", en.ID)
	add("keirouter.audit.action", en.Action)
	add("keirouter.audit.outcome", en.Outcome)
	add("keirouter.tenant.id", en.TenantID)
	add("user.id", en.Actor)
	add("keirouter.audit.actor.type", en.ActorType)
	add("keirouter.audit.resource.type", en.ResourceType)
	add("keirouter.audit.resource.id", en.Target)
	add("client.address", en.ClientIP)
	add("user_agent.original", en.UserAgent)
	add("http.request.method", en.HTTPMethod)
	add("http.route", en.HTTPRoute)
	if en.StatusCode > 0 {
		attrs = append(attrs, otlpKeyValue{Key: "http.response.status_code", Value: intVal(int64(en.StatusCode))})
	}
	add("keirouter.request.id", en.RequestID)
	add("keirouter.audit.chain.id", en.ChainID)
	if en.ChainSeq > 0 {
		attrs = append(attrs, otlpKeyValue{Key: "keirouter.audit.chain.seq", Value: intVal(en.ChainSeq)})
	}
	add("keirouter.audit.hash", en.Hash)
	if en.Detail != "" && en.Detail != "{}" {
		var details map[string]string
		if json.Unmarshal([]byte(en.Detail), &details) == nil {
			for _, kv := range stringAttrs(details) {
				kv.Key = "keirouter.audit.detail." + kv.Key
				attrs = append(attrs, kv)
			}
		}
	}
	rec := otlpLogRecord{
		TimeUnixNano:         strconv.FormatInt(en.CreatedAt.UnixNano(), 10),
		ObservedTimeUnixNano: observedUnixNano,
		SeverityNumber:       severityNumber(en.Severity),
		SeverityText:         en.Severity,
		EventName:            eventName,
		Body:                 strVal(summary(en)),
		Attributes:           attrs,
	}
	if validHexID(en.TraceID, 32) {
		rec.TraceID = en.TraceID
		if validHexID(en.SpanID, 16) {
			rec.SpanID = en.SpanID
		}
	}
	return rec
}

// summary is the human-readable record body, e.g.
// "dashboard session:1a2b keys.delete key_123 -> success".
func summary(en Entry) string {
	var b strings.Builder
	if en.ActorType != "" {
		b.WriteString(en.ActorType)
		b.WriteByte(' ')
	}
	if en.Actor != "" {
		b.WriteString(en.Actor)
		b.WriteByte(' ')
	}
	b.WriteString(en.Action)
	if en.Target != "" {
		b.WriteByte(' ')
		b.WriteString(en.Target)
	}
	b.WriteString(" -> ")
	b.WriteString(en.Outcome)
	return b.String()
}
