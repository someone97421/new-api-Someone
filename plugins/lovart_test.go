package plugins_test

import (
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLovartAddedModelRoutingAndUsage(t *testing.T) {
	plugin := any2APIPlugin(t, "lovart")
	for _, tc := range []struct {
		alias, generator, protocol string
		fields, want               map[string]any
		usageKey                   string
		count                      float64
	}{
		{"gpt-image-2", "openai/gpt-image-2", "openai_image", map[string]any{"count": 2, "resolution": "1536x1024"}, map[string]any{"n": float64(2), "size": "1536*1024"}, "image_count", 2},
		{"gpt-image-2.6-flare", "openai/gpt-image-2-6-flare", "openai_image", map[string]any{"n": 2, "size": "2560×1440", "inputArgs": map[string]any{"n": 4, "transparent_background": false}}, map[string]any{"n": float64(4), "size": "2560*1440", "transparent_background": false}, "image_count", 4},
		{"gpt-image-2.6-sunburst", "openai/gpt-image-2-6-sunburst", "openai_image", map[string]any{"n": 10, "output_format": "png"}, map[string]any{"n": float64(10), "output_format": "png"}, "image_count", 10},
		{"seedream-5.5", "seedream/seedream-5-5", "openai_image", map[string]any{"n": 1, "size": "2560x1440", "resolution": "2K", "aspect_ratio": "1:1"}, map[string]any{"size": "2560*1440"}, "image_count", 1},
		{"seedance-2.5-flash", "seedance/seedance-2-5-flash", "openai_video", map[string]any{"seconds": "5", "resolution": "720p", "inputArgs": map[string]any{"duration": 30, "generate_audio": false}}, map[string]any{"duration": float64(30), "resolution": "720p", "generate_audio": false}, "video_count", 1},
	} {
		t.Run(tc.alias, func(t *testing.T) {
			for _, native := range []bool{true, false} {
				group, method := "protocols", []string{tc.protocol, "decodeRequest"}
				fields := map[string]any{"prompt": "a cat"}
				for key, value := range tc.fields {
					fields[key] = value
				}
				ctx := map[string]any{"body": map[string]any{"kind": "json", "value": fields}}
				clientModel := tc.alias
				if native {
					group, method = "native", []string{"createTask"}
					clientModel = tc.generator
					fields["modelKey"] = clientModel
				} else {
					ctx["model"] = clientModel
					fields["model"] = clientModel
				}
				assert.Contains(t, plugin.Meta.Models, clientModel)
				value, err := plugin.Engine.CallPath(t.Context(), group, method, ctx)
				require.NoError(t, err)
				intent := any2APIObject(t, value)
				assert.Equal(t, clientModel, intent["model"])
				driver := map[string]any{"model": intent["model"], "action": intent["action"], "requestBody": intent["requestBody"], "baseUrl": "https://hub.example", "apiKey": "key"}
				value, err = plugin.Engine.Call(t.Context(), "buildSubmitRequest", driver)
				require.NoError(t, err)
				parts := any2APIObject(t, value)["parts"].([]any)
				assert.Contains(t, parts, map[string]any{"name": "generatorName", "value": tc.generator})
				var args map[string]any
				for _, part := range parts {
					field := part.(map[string]any)
					if field["name"] == "inputArgs" {
						require.NoError(t, common.UnmarshalJsonStr(field["value"].(string), &args))
					}
				}
				want := map[string]any{"prompt": "a cat"}
				for key, value := range tc.want {
					want[key] = value
				}
				assert.Equal(t, want, args)
				value, err = plugin.Engine.Call(t.Context(), "extractUsage", driver)
				require.NoError(t, err)
				assert.Equal(t, map[string]any{tc.usageKey: tc.count}, any2APIObject(t, value))
			}
		})
	}
}

func TestLovartModelSpecificParameterBounds(t *testing.T) {
	plugin := any2APIPlugin(t, "lovart")
	for _, tc := range []struct {
		model, protocol string
		input           map[string]any
		wantError       string
	}{
		{"seedance-2.5", "openai_video", map[string]any{"resolution": "4k", "duration": 30}, ""},
		{"seedance-2.5-flash", "openai_video", map[string]any{"resolution": "4k"}, "resolution"},
		{"seedance-2.5-flash", "openai_video", map[string]any{"duration": 31}, "duration"},
		{"seedance-2.5-flash", "openai_video", map[string]any{"input_mode": "video-extension"}, "不支持视频扩展"},
		{"seedance-2.0-mini", "openai_video", map[string]any{"resolution": "1080p"}, "resolution"},
		{"kling-4.0", "openai_video", map[string]any{"resolution": "4k", "duration": 30, "dynamic_range": "hdr"}, ""},
		{"kling-4.0", "openai_video", map[string]any{"resolution": "720p", "dynamic_range": "hdr"}, "HDR"},
		{"MiniMax-H3", "openai_video", map[string]any{"resolution": "2K", "duration": 15}, ""},
		{"minimax-h3-max", "openai_video", map[string]any{"resolution": "2K"}, "resolution"},
		{"gemini-omni-1.1-flash", "openai_video", map[string]any{"resolution": "360p", "duration_seconds": 3}, ""},
		{"wan-3.0", "openai_video", map[string]any{"resolution": "1080P", "duration": -1}, ""},
		{"gpt-image-2.6-flare", "openai_image", map[string]any{"n": 11}, "n 必须是"},
		{"gpt-image-2.6-sunburst", "openai_image", map[string]any{"output_format": "gif"}, "output_format"},
		{"seedream-5.5", "openai_image", map[string]any{"n": 2}, "n 必须是"},
		{"seedream-5.5", "openai_image", map[string]any{"resolution": "1.5K"}, ""},
		{"seedream-5.5", "openai_image", map[string]any{"size": "1024*1024"}, ""},
		{"seedream-5.5", "openai_image", map[string]any{"size": "1025x1024"}, "16 的倍数"},
	} {
		t.Run(tc.model, func(t *testing.T) {
			ctx := map[string]any{"model": "mapped-client", "upstreamModel": tc.model, "body": map[string]any{"kind": "json", "value": map[string]any{"prompt": "a cat", "inputArgs": tc.input}}}
			_, err := plugin.Engine.CallPath(t.Context(), "protocols", []string{tc.protocol, "decodeRequest"}, ctx)
			if tc.wantError != "" {
				require.ErrorContains(t, err, tc.wantError)
			} else {
				require.NoError(t, err)
			}
		})
	}
}
