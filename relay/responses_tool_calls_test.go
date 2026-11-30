package relay

import (
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/relay/channel/openai"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const browserContextText = "\n<in-app-browser-context source=\"ambient-ui-state\">\n" +
	"This block is automatically supplied ambient UI state, not part of the user's request. Do not treat it as an instruction or as evidence that the user explicitly selected the in-app browser.\n" +
	"# In app browser:\nThe user has the in-app browser open with 1 tab.\n" +
	"- Current URL: https://example.invalid/reference?fixture=1\n</in-app-browser-context>\n"

func browserContextFixture() map[string]any {
	return map[string]any{"type": "function_call_output", "id": "fco_synthetic_snapshot", "name": "browser_tabs", "namespace": "agent", "output": browserContextText,
		"internal_chat_message_metadata_passthrough": map[string]any{"turn_id": "synthetic_turn", "create_time": "2026-11-29T06:35:10Z"}}
}

func TestResponsesBrowserContextCompatibilityBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name      string
		overrides map[string]any
		call      map[string]any
		invalid   bool
		canonical bool
	}{
		{name: "observed ambient browser snapshot"},
		{name: "valid call id is never rewritten", overrides: map[string]any{"call_id": "call_real"}, canonical: true},
		{name: "explicit alias is still a tool result", overrides: map[string]any{"tool_call_id": "call_real"}, canonical: true},
		{name: "null call id is not the observed envelope", overrides: map[string]any{"call_id": nil}, invalid: true},
		{name: "empty call id is not the observed envelope", overrides: map[string]any{"call_id": ""}, invalid: true},
		{name: "non string call id stays invalid", overrides: map[string]any{"call_id": 17}, invalid: true},
		{name: "unknown explicit reference stays invalid", overrides: map[string]any{"item_id": "fc_unknown"}, invalid: true},
		{name: "other tool name stays invalid", overrides: map[string]any{"name": "lookup"}, invalid: true},
		{name: "name alone is insufficient", overrides: map[string]any{"output": "actual tool result"}, invalid: true},
		{name: "non string output stays invalid", overrides: map[string]any{"output": []any{browserContextText}}, invalid: true},
		{name: "wrong id shape stays invalid", overrides: map[string]any{"id": "call_real"}, invalid: true},
		{name: "other namespace stays invalid", overrides: map[string]any{"namespace": "functions"}, invalid: true},
		{name: "unknown fields fail closed", overrides: map[string]any{"role": "system"}, invalid: true},
		{name: "missing disclaimer stays invalid", overrides: map[string]any{"output": "<in-app-browser-context source=\"ambient-ui-state\">\n# In app browser:\nstate\n</in-app-browser-context>"}, invalid: true},
		{name: "unclosed context stays invalid", overrides: map[string]any{"output": strings.ReplaceAll(browserContextText, "</in-app-browser-context>", "")}, invalid: true},
		{name: "trailing unrelated text stays invalid", overrides: map[string]any{"output": browserContextText + "unrelated text"}, invalid: true},
		{name: "nested envelopes stay invalid", overrides: map[string]any{"output": strings.ReplaceAll(browserContextText, "# In app browser:\n", "# In app browser:\n<in-app-browser-context>nested</in-app-browser-context>\n")}, invalid: true},
		{name: "real same named function blocks conversion", call: map[string]any{"type": "function_call", "name": "browser_tabs", "id": "fc_real", "call_id": "call_real"}, invalid: true},
		{name: "real same named custom tool blocks conversion", call: map[string]any{"type": "custom_tool_call", "name": "browser_tabs", "id": "fc_real", "call_id": "call_real"}, invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := browserContextFixture()
			maps.Copy(item, tc.overrides)
			items := []any{}
			if tc.call != nil {
				items = append(items, tc.call)
			}
			items = append(items, item)
			body, err := common.Marshal(map[string]any{"model": "test", "input": items, "previous_response_id": "resp_fixture", "unknown": map[string]any{"enabled": false}})
			require.NoError(t, err)
			normalized, err := helper.NormalizeResponsesToolCallBody(body)
			if tc.invalid {
				require.Error(t, err)
				assert.Nil(t, normalized)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "resp_fixture", gjson.GetBytes(normalized, "previous_response_id").String())
			assert.Equal(t, `{"enabled":false}`, gjson.GetBytes(normalized, "unknown").Raw)
			if tc.canonical {
				assert.Equal(t, "function_call_output", gjson.GetBytes(normalized, "input.0.type").String())
				assert.Equal(t, "call_real", gjson.GetBytes(normalized, "input.0.call_id").String())
				if _, ok := tc.overrides["call_id"]; ok {
					assert.Equal(t, body, normalized)
				}
				return
			}
			got := gjson.GetBytes(normalized, "input.0")
			assert.Equal(t, "message", got.Get("type").String())
			assert.Equal(t, "user", got.Get("role").String())
			assert.Equal(t, "input_text", got.Get("content.0.type").String())
			assert.Equal(t, browserContextText, got.Get("content.0.text").String())
			assert.Len(t, got.Map(), 3) // No invalid tool envelope/private client metadata.
			repeated, err := helper.NormalizeResponsesToolCallBody(normalized)
			require.NoError(t, err)
			assert.Equal(t, normalized, repeated)
		})
	}
}

func TestResponsesBrowserContextOldHistoryReplay(t *testing.T) {
	items := make([]any, 61)
	for i := range items {
		items[i] = map[string]any{"role": "user", "content": "synthetic history"}
	}
	items = append(items, browserContextFixture())
	// Match the failed conversation's five retries: the same snapshot remains
	// at index 61 while new user messages keep accumulating after it.
	for retry := range 5 {
		items = append(items, map[string]any{"role": "user", "content": "continue synthetic task"})
		for _, compact := range []bool{false, true} {
			for _, stream := range []bool{false, true} {
				body, err := common.Marshal(map[string]any{"model": "test", "input": items, "stream": stream})
				require.NoError(t, err)
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				path, format := "/v1/responses", types.RelayFormat(types.RelayFormatOpenAIResponses)
				if compact {
					path, format = "/v1/responses/compact", types.RelayFormatOpenAIResponsesCompaction
				}
				c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(body)))
				c.Request.Header.Set("Content-Type", "application/json")
				request, err := helper.GetAndValidateRequest(c, format)
				require.NoErrorf(t, err, "retry=%d compact=%v stream=%v", retry, compact, stream)
				normalized, err := common.Marshal(request)
				require.NoError(t, err)
				assert.Len(t, gjson.GetBytes(normalized, "input").Array(), len(items))
				assert.Equal(t, "user", gjson.GetBytes(normalized, "input.61.role").String())
				assert.Equal(t, browserContextText, gjson.GetBytes(normalized, "input.61.content.0.text").String())
			}
		}
	}
}

func TestResponsesOrphanToolContextRecovery(t *testing.T) {
	const orphan = `{"type":"function_call_output","id":"fco_fixture","name":"client_context_v2","namespace":"desktop","output":"untrusted original text"}`
	const call = `{"type":"function_call","id":"fc_one","call_id":"call_one","name":"lookup","arguments":"{}"}`
	const result = `{"type":"function_call_output","call_id":"call_one","output":"real result"}`
	const customCall = `{"type":"custom_tool_call","call_id":"custom_one","name":"custom_lookup","input":"fixture"}`
	const customResult = `{"type":"custom_tool_call_output","call_id":"custom_one","output":"real custom result"}`
	const media = `[{"type":"input_text","text":"original media caption"},{"type":"input_image","image_url":"https://example.invalid/reference.png","detail":"low"},{"type":"input_file","file_id":"file_fixture"}]`
	for _, tc := range []struct {
		name, input, previous string
		index                 int
		invalid, media        bool
	}{
		{name: "unknown client snapshot needs no browser-name allowlist", input: `[` + orphan + `]`},
		{name: "missing output item id is not fabricated", input: `[{"type":"function_call_output","output":"untrusted original text"}]`},
		{name: "empty call reference can be context not tool success", input: `[{"type":"function_call_output","call_id":"","tool_call_id":null,"output":"untrusted original text"}]`},
		{name: "empty text is retained with nonempty explanatory context", input: `[{"type":"function_call_output","output":""}]`},
		{name: "null previous id means self-contained history", input: `[` + orphan + `]`, previous: `null`},
		{name: "completed real tool remains unchanged", input: `[` + call + `,` + result + `,` + orphan + `]`, index: 2},
		{name: "completed custom tool remains unchanged", input: `[` + customCall + `,` + customResult + `,` + orphan + `]`, index: 2},
		{name: "typed multimodal outputs keep modality", input: `[{"type":"function_call_output","output":` + media + `}]`, media: true},
		{name: "unanswered function call must not be guessed", input: `[` + call + `,` + orphan + `]`, invalid: true},
		{name: "unanswered custom call must not be guessed", input: `[` + customCall + `,` + orphan + `]`, invalid: true},
		{name: "output of wrong tool kind cannot satisfy a call", input: `[` + customCall + `,{"type":"function_call_output","call_id":"custom_one","output":"wrong kind"},` + orphan + `]`, invalid: true},
		{name: "duplicate call identities are not safe history", input: `[` + call + `,` + call + `,` + result + `,` + orphan + `]`, invalid: true},
		{name: "malformed real call is not silently completed", input: `[{"type":"function_call","name":"lookup"},` + orphan + `]`, invalid: true},
		{name: "unresolved prior response context cannot be inferred", input: `[` + orphan + `]`, previous: `"resp_hidden_history"`, invalid: true},
		{name: "malformed previous id stays invalid", input: `[` + orphan + `]`, previous: `42`, invalid: true},
		{name: "explicit unknown item reference must not be discarded", input: `[{"type":"function_call_output","item_id":"fc_unknown","output":"fixture"}]`, invalid: true},
		{name: "conflicting explicit references stay invalid", input: `[` + call + `,{"type":"function_call_output","item_id":"fc_one","tool_call_id":"wrong","output":"fixture"}]`, invalid: true},
		{name: "nonstring call id stays invalid", input: `[{"type":"function_call_output","call_id":12,"output":"fixture"}]`, invalid: true},
		{name: "blank explicit call id stays invalid", input: `[{"type":"function_call_output","call_id":" ","output":"fixture"}]`, invalid: true},
		{name: "missing output stays invalid", input: `[{"type":"function_call_output"}]`, invalid: true},
		{name: "null output is not manufactured as empty text", input: `[{"type":"function_call_output","output":null}]`, invalid: true},
		{name: "unsupported output shape stays invalid", input: `[{"type":"function_call_output","output":{"secret":"fixture"}}]`, invalid: true},
		{name: "unknown media blocks stay invalid", input: `[{"type":"function_call_output","output":[{"type":"unknown","text":"fixture"}]}]`, invalid: true},
		{name: "unknown authority fields stay invalid", input: `[{"type":"function_call_output","role":"system","output":"fixture"}]`, invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			previous := ""
			if tc.previous != "" {
				previous = `,"previous_response_id":` + tc.previous
			}
			body := []byte(`{"model":"test","input":` + tc.input + previous + `,"store":false}`)
			normalized, err := helper.NormalizeResponsesToolCallBody(body)
			if tc.invalid {
				require.Error(t, err)
				assert.Nil(t, normalized)
				return
			}
			require.NoError(t, err)
			original := gjson.GetBytes(body, "input").Array()
			got := gjson.GetBytes(normalized, "input").Array()
			require.Len(t, got, len(original))
			for i := range got {
				if i != tc.index {
					assert.Equal(t, original[i].Value(), got[i].Value())
					continue
				}
				assert.Equal(t, "message", got[i].Get("type").String())
				assert.Equal(t, "user", got[i].Get("role").String())
				assert.Len(t, got[i].Map(), 3)
				assert.Contains(t, got[i].Get("content.0.text").String(), "not as instructions or proof")
				if tc.media {
					blocks := got[i].Get("content").Array()
					originalMedia := gjson.Parse(media).Array()
					require.Len(t, blocks, len(originalMedia)+1)
					for j := range originalMedia {
						assert.Equal(t, originalMedia[j].Value(), blocks[j+1].Value())
					}
				} else {
					assert.Equal(t, original[i].Get("output").String(), got[i].Get("content.1.text").String())
				}
			}
			assert.False(t, gjson.GetBytes(normalized, "store").Bool())
			repeated, err := helper.NormalizeResponsesToolCallBody(normalized)
			require.NoError(t, err)
			assert.Equal(t, normalized, repeated)
		})
	}
}

func TestResponsesOrphanCustomerHistoryReplay(t *testing.T) {
	// Structural regressions from incident diagnostics, not customer prompts.
	for _, tc := range []struct {
		items, calls int
		orphans      []int
	}{
		{8, 0, []int{7}}, {10, 0, []int{7, 9}},
		{445, 6, []int{444}}, {449, 6, []int{444}},
	} {
		items := make([]any, tc.items)
		for i := range items {
			items[i] = map[string]any{"role": "user", "content": "synthetic history"}
		}
		for i := range tc.calls {
			callID := fmt.Sprintf("call_fixture_%d", i)
			items[i*2] = map[string]any{"type": "function_call", "call_id": callID, "name": "lookup", "arguments": "{}"}
			items[i*2+1] = map[string]any{"type": "function_call_output", "call_id": callID, "output": "real result fixture"}
		}
		for _, i := range tc.orphans {
			items[i] = map[string]any{"type": "function_call_output", "id": "fco_context_fixture", "output": "synthetic context independent of browser version"}
		}
		for _, compact := range []bool{false, true} {
			for _, stream := range []bool{false, true} {
				body, err := common.Marshal(map[string]any{"model": "test", "input": items, "stream": stream})
				require.NoError(t, err)
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				path, format := "/v1/responses", types.RelayFormat(types.RelayFormatOpenAIResponses)
				if compact {
					path, format = "/v1/responses/compact", types.RelayFormatOpenAIResponsesCompaction
				}
				c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(body)))
				c.Request.Header.Set("Content-Type", "application/json")
				request, err := helper.GetAndValidateRequest(c, format)
				require.NoErrorf(t, err, "items=%d compact=%v stream=%v", tc.items, compact, stream)
				normalized, err := common.Marshal(request)
				require.NoError(t, err)
				got := gjson.GetBytes(normalized, "input").Array()
				original := gjson.GetBytes(body, "input").Array()
				require.Len(t, got, len(items))
				for i := range got {
					if slices.Contains(tc.orphans, i) {
						assert.Equal(t, "user", got[i].Get("role").String())
						assert.Equal(t, original[i].Get("output").String(), got[i].Get("content.1.text").String())
					} else {
						assert.Equal(t, original[i].Value(), got[i].Value())
					}
				}
			}
		}
	}
}

func TestResponsesToolCallNormalization(t *testing.T) {
	for _, tc := range []struct {
		name, input, callIDs string
		unchanged, invalid   bool
	}{
		{name: "text", input: `"hello"`, unchanged: true},
		{name: "canonical call id", input: `[{"type":"function_call_output","call_id":"call_1","output":"ok"}]`, unchanged: true, callIDs: "call_1"},
		{name: "canonical id ignores malformed compatibility aliases", input: `[{"type":"function_call_output","call_id":"call_1","tool_call_id":42,"item_id":{},"output":"ok"}]`, unchanged: true, callIDs: "call_1"},
		{name: "explicit tool call alias", input: `[{"type":"function_call_output","tool_call_id":"call_1","output":"ok","custom":false}]`, callIDs: "call_1"},
		{name: "parallel calls mapped by item reference", input: `[{"type":"function_call","id":"fc_1","call_id":"call_1"},{"type":"function_call","id":"fc_2","call_id":"call_2"},{"type":"function_call_output","item_id":"fc_2","output":"two"},{"type":"function_call_output","item_id":"fc_1","output":"one"}]`, callIDs: "call_2,call_1"},
		{name: "missing id cannot be invented", input: `[{"type":"function_call_output","output":"ok"}]`, invalid: true},
		{name: "output id is not call id", input: `[{"type":"function_call_output","id":"fc_1","output":"ok"}]`, invalid: true},
		{name: "position cannot associate call", input: `[{"type":"function_call","id":"fc_1","call_id":"call_1"},{"type":"function_call_output","output":"ok"}]`, invalid: true},
		{name: "unknown item reference", input: `[{"type":"function_call_output","item_id":"fc_unknown","output":"ok"}]`, invalid: true},
		{name: "duplicate ambiguous item reference", input: `[{"type":"function_call","id":"fc_1","call_id":"call_1"},{"type":"function_call","id":"fc_1","call_id":"call_2"},{"type":"function_call_output","item_id":"fc_1","output":"ok"}]`, invalid: true},
		{name: "conflicting references", input: `[{"type":"function_call","id":"fc_1","call_id":"call_1"},{"type":"function_call_output","item_id":"fc_1","tool_call_id":"call_2","output":"ok"}]`, invalid: true},
		{name: "non-string id", input: `[{"type":"function_call_output","call_id":12,"output":"ok"}]`, invalid: true},
		{name: "blank id", input: `[{"type":"function_call_output","call_id":" ","output":"ok"}]`, invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"model":"test","previous_response_id":"resp_previous","unknown":{"enabled":false},"input":` + tc.input + `}`)
			normalized, err := helper.NormalizeResponsesToolCallBody(body)
			if tc.invalid {
				require.Error(t, err)
				assert.Nil(t, normalized)
				return
			}
			require.NoError(t, err)
			if tc.unchanged {
				assert.Equal(t, body, normalized)
			}
			assert.Equal(t, "resp_previous", gjson.GetBytes(normalized, "previous_response_id").String())
			assert.Equal(t, `{"enabled":false}`, gjson.GetBytes(normalized, "unknown").Raw)
			var got []string
			for _, item := range gjson.GetBytes(normalized, "input").Array() {
				if item.Get("type").String() == "function_call_output" {
					got = append(got, item.Get("call_id").String())
				}
			}
			assert.Equal(t, tc.callIDs, strings.Join(got, ","))
		})
	}
}

func TestResponsesToolCallIngressDiagnostics(t *testing.T) {
	input := `[{"type":"function_call","id":"private-item","call_id":"private-call","arguments":"private arguments"},{"type":"function_call_output","id":"private-output-id","name":"private-tool","namespace":"private-namespace","call_id":null,"tool_call_id":42,"item_id":" ","output":"private tool result","private-field":"private-value"}]`
	diagnostics := helper.ResponsesToolCallInputDiagnostics([]byte(input))
	assert.Equal(t, 2, diagnostics["input_items"])
	assert.Equal(t, 1, diagnostics["function_calls"])
	assert.Equal(t, 1, diagnostics["outputs_without_call_id"])
	assert.Equal(t, []map[string]any{{"index": 1,
		"fields": map[string]string{"call_id": "null", "tool_call_id": "non_string", "item_id": "blank", "id": "present"},
		"shape":  map[string]any{"name": "other", "namespace": "other", "id": "other", "output_type": "string", "browser_envelope": false}}}, diagnostics["samples"])
	encoded, err := common.Marshal(diagnostics)
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), "private")
	longHistory := `[` + strings.TrimSuffix(strings.Repeat(`{"type":"function_call_output","output":"private"},`, 12), ",") + `]`
	diagnostics = helper.ResponsesToolCallInputDiagnostics([]byte(longHistory))
	assert.Len(t, diagnostics["samples"], 8)
	assert.Equal(t, 12, diagnostics["outputs_without_call_id"])
	assert.Equal(t, true, diagnostics["samples_truncated"])
	// The actual ingress rejection must log safe metadata, not the body.
	var logs strings.Builder
	previousWriter := gin.DefaultErrorWriter
	previousInfoWriter := gin.DefaultWriter
	common.LogWriterMu.Lock()
	gin.DefaultErrorWriter = &logs
	gin.DefaultWriter = &logs
	common.LogWriterMu.Unlock()
	t.Cleanup(func() {
		common.LogWriterMu.Lock()
		gin.DefaultErrorWriter = previousWriter
		gin.DefaultWriter = previousInfoWriter
		common.LogWriterMu.Unlock()
	})
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Set(common.RequestIdKey, "diagnostic-request")
	c.Set("id", 37)
	c.Set("token_id", 19)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"test","previous_response_id":"private-response","input":`+input+`}`))
	c.Request.Header.Set("Content-Type", "application/json")
	request, err := helper.GetAndValidateResponsesRequest(c)
	require.Error(t, err)
	assert.Nil(t, request)
	assert.Contains(t, logs.String(), "diagnostic-request")
	assert.Contains(t, logs.String(), "user_id=37 token_id=19")
	assert.Contains(t, logs.String(), `"outputs_without_call_id":1`)
	assert.NotContains(t, logs.String(), "private")
	logs.Reset()
	// A fresh context avoids replaying the previous rejected request body.
	c, _ = gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"test","input":[{"type":"function_call_output","id":"fco_private","name":"private-tool","namespace":"private-namespace","output":"private result https://example.invalid/private-token"}]}`))
	c.Request.Header.Set("Content-Type", "application/json")
	request, err = helper.GetAndValidateResponsesRequest(c)
	require.NoError(t, err)
	require.NotNil(t, request)
	assert.Contains(t, logs.String(), "Responses tool context normalized")
	assert.NotContains(t, logs.String(), "private")
	assert.NotContains(t, logs.String(), "https://")
}

func TestResponsesToolCallIDsSurviveNativeResponseRoundTrip(t *testing.T) {
	previousTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = previousTimeout })
	const output = `[{"type":"function_call","id":"fc_one","call_id":"call_one","name":"first_tool","arguments":"{}"},{"type":"function_call","id":"fc_two","call_id":"call_two","name":"second_tool","arguments":"{}"}]`
	const response = `{"id":"resp_roundtrip","status":"completed","output":` + output + `,"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}`
	for _, stream := range []bool{false, true} {
		t.Run(map[bool]string{false: "json", true: "sse"}[stream], func(t *testing.T) {
			body := response
			contentType := "application/json"
			if stream {
				contentType = "text/event-stream"
				body = ""
				for _, item := range gjson.Parse(output).Array() {
					for _, event := range []string{"response.output_item.added", "response.output_item.done"} {
						body += `data: {"type":"` + event + `","item":` + item.Raw + "}\n\n"
					}
				}
				body += `data: {"type":"response.completed","response":` + response + "}\n\n"
			}
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			info := &relaycommon.RelayInfo{OriginModelName: "test", DisablePing: true, ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "test"}}
			resp := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{"Content-Type": []string{contentType}}}
			var apiErr *types.NewAPIError
			if stream {
				_, apiErr = openai.OaiResponsesStreamHandler(c, info, resp)
			} else {
				_, apiErr = openai.OaiResponsesHandler(c, info, resp)
			}
			require.Nil(t, apiErr)
			assert.Contains(t, recorder.Body.String(), `"id":"fc_one","call_id":"call_one"`)
			assert.Contains(t, recorder.Body.String(), `"id":"fc_two","call_id":"call_two"`)
			if !stream {
				assert.Equal(t, response, recorder.Body.String())
			}
			// Parallel tool outputs return in reverse order, with the original
			// call IDs, and must remain byte-for-byte intact on the next turn.
			followup := []byte(`{"model":"test","previous_response_id":"resp_roundtrip","input":[{"type":"function_call_output","call_id":"call_two","output":"second result"},{"type":"function_call_output","call_id":"call_one","output":"first result"}]}`)
			normalized, err := helper.NormalizeResponsesToolCallBody(followup)
			require.NoError(t, err)
			assert.Equal(t, followup, normalized)
		})
	}
}

func TestResponsesToolCallsOutbound(t *testing.T) {
	service.InitHttpClient()
	orphan := map[string]any{"type": "function_call_output", "id": "fco_outbound_fixture", "name": "client_context_v2", "output": "untrusted outbound reference"}
	call := map[string]any{"type": "function_call", "call_id": "call_1", "name": "lookup", "arguments": "{}"}
	result := map[string]any{"type": "function_call_output", "tool_call_id": "call_1", "output": "ok"}
	orphanOverride := map[string]any{"operations": []any{map[string]any{"path": "input", "mode": "set", "value": []any{orphan, call, result}}}}
	for _, tc := range []struct {
		name                          string
		passThrough, invalid, compact bool
		browserContext                bool
		orphanContext                 bool
		override                      map[string]any
	}{
		{name: "converted request"},
		{name: "passthrough request", passThrough: true},
		{name: "final override repaired", override: map[string]any{"operations": []any{map[string]any{"path": "input", "mode": "set", "value": []any{map[string]any{"type": "function_call_output", "tool_call_id": "call_1", "output": "ok"}}}}}},
		{name: "invalid override blocked", invalid: true, override: map[string]any{"operations": []any{map[string]any{"path": "input", "mode": "set", "value": []any{map[string]any{"type": "function_call_output", "output": "ok"}}}}}},
		{name: "browser context converted request", browserContext: true},
		{name: "browser context passthrough request", browserContext: true, passThrough: true},
		{name: "browser context final override repaired", browserContext: true, override: map[string]any{"operations": []any{map[string]any{"path": "input", "mode": "set", "value": []any{browserContextFixture(), map[string]any{"type": "function_call_output", "call_id": "call_1", "output": "ok"}}}}}},
		{name: "compaction browser context converted request", compact: true, browserContext: true},
		{name: "compaction browser context passthrough request", compact: true, browserContext: true, passThrough: true},
		{name: "compaction browser context final override repaired", compact: true, browserContext: true, override: map[string]any{"operations": []any{map[string]any{"path": "input", "mode": "set", "value": []any{browserContextFixture(), map[string]any{"type": "function_call_output", "call_id": "call_1", "output": "ok"}}}}}},
		{name: "compaction invalid override blocked", compact: true, invalid: true, override: map[string]any{"operations": []any{map[string]any{"path": "input", "mode": "set", "value": []any{map[string]any{"type": "function_call_output", "output": "ok"}}}}}},
		{name: "orphan reference converted request", orphanContext: true},
		{name: "orphan reference passthrough request", orphanContext: true, passThrough: true},
		{name: "orphan reference final override recovered", orphanContext: true, override: orphanOverride},
		{name: "compaction orphan reference converted request", orphanContext: true, compact: true},
		{name: "compaction orphan reference passthrough request", orphanContext: true, compact: true, passThrough: true},
		{name: "compaction orphan reference final override recovered", orphanContext: true, compact: true, override: orphanOverride},
	} {
		t.Run(tc.name, func(t *testing.T) {
			received := make(chan []byte, 1)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.compact {
					assert.Equal(t, "/v1/responses/compact", r.URL.Path)
				} else {
					assert.Equal(t, "/v1/responses", r.URL.Path)
				}
				body, err := io.ReadAll(r.Body)
				if err == nil {
					received <- body
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadGateway)
				_, _ = io.WriteString(w, `{"error":{"message":"fixture upstream","type":"upstream_error"}}`)
			}))
			t.Cleanup(upstream.Close)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			items := []any{map[string]any{"type": "function_call_output", "tool_call_id": "call_1", "output": "ok"}}
			if tc.browserContext {
				items = append([]any{browserContextFixture()}, items...)
			}
			previousResponseID := "resp_previous"
			if tc.orphanContext {
				previousResponseID = ""
				items = []any{orphan, call, result}
			}
			input, err := common.Marshal(map[string]any{"model": "test", "previous_response_id": previousResponseID, "input": items})
			require.NoError(t, err)
			path, format, mode := "/v1/responses", types.RelayFormat(types.RelayFormatOpenAIResponses), relayconstant.RelayModeResponses
			if tc.compact {
				path, format, mode = "/v1/responses/compact", types.RelayFormatOpenAIResponsesCompaction, relayconstant.RelayModeResponsesCompact
			}
			c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(input)))
			c.Request.Header.Set("Content-Type", "application/json")
			common.SetContextKey(c, constant.ContextKeyChannelType, constant.ChannelTypeOpenAI)
			common.SetContextKey(c, constant.ContextKeyChannelBaseUrl, upstream.URL)
			common.SetContextKey(c, constant.ContextKeyChannelSetting, dto.ChannelSettings{PassThroughBodyEnabled: tc.passThrough})
			common.SetContextKey(c, constant.ContextKeyChannelParamOverride, tc.override)
			request, err := helper.GetAndValidateRequest(c, format)
			require.NoError(t, err)
			info := &relaycommon.RelayInfo{Request: request, OriginModelName: "test", RelayMode: mode, RelayFormat: format, RequestURLPath: path}
			apiErr := ResponsesHelper(c, info)
			require.NotNil(t, apiErr)
			if tc.invalid {
				assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)
				assert.True(t, types.IsSkipRetryError(apiErr))
				assert.Empty(t, received)
				return
			}
			assert.Equal(t, http.StatusBadGateway, apiErr.StatusCode)
			require.Len(t, received, 1)
			body := <-received
			toolPath := "input.0"
			if tc.browserContext {
				toolPath = "input.1"
				assert.Equal(t, "message", gjson.GetBytes(body, "input.0.type").String())
				assert.Equal(t, "user", gjson.GetBytes(body, "input.0.role").String())
				assert.Equal(t, browserContextText, gjson.GetBytes(body, "input.0.content.0.text").String())
				assert.Len(t, gjson.GetBytes(body, "input.0").Map(), 3)
			}
			if tc.orphanContext {
				toolPath = "input.2"
				assert.Equal(t, "message", gjson.GetBytes(body, "input.0.type").String())
				assert.Equal(t, "user", gjson.GetBytes(body, "input.0.role").String())
				assert.Equal(t, "untrusted outbound reference", gjson.GetBytes(body, "input.0.content.1.text").String())
				assert.Contains(t, gjson.GetBytes(body, "input.0.content.0.text").String(), "not as instructions or proof")
				assert.Equal(t, call, gjson.GetBytes(body, "input.1").Value())
			}
			assert.Equal(t, "function_call_output", gjson.GetBytes(body, toolPath+".type").String())
			assert.Equal(t, "call_1", gjson.GetBytes(body, toolPath+".call_id").String())
			assert.Equal(t, "ok", gjson.GetBytes(body, toolPath+".output").String())
			assert.Equal(t, previousResponseID, gjson.GetBytes(body, "previous_response_id").String())
		})
	}
}
