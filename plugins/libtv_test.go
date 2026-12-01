package plugins_test

import (
	"testing"

	"github.com/QuantumNous/new-api/pkg/jsplugin"
	builtinplugins "github.com/QuantumNous/new-api/plugins"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLibTVNewModels(t *testing.T) {
	source, err := builtinplugins.Source("libtv")
	require.NoError(t, err)
	plugin, err := jsplugin.NewRegistry().RegisterFactory(source, jsplugin.Options{Key: "libtv"})
	require.NoError(t, err)
	for _, tc := range []struct {
		model, protocol, capability, resolution, ratio string
		fields                                         map[string]any
	}{
		{"magi-2", "openai_video", "magi-2", "1080p", "16:9", map[string]any{"extra": map[string]any{"modeType": "text2video"}}},
		{"seedance-2.5-flash", "openai_video", "star-video2.5-flash", "720p", "auto", map[string]any{"modeType": "videoEdit2video", "seconds": "0"}},
		{"star-video2.5-draft", "openai_video", "star-video2.5-draft", "480p", "auto", nil},
		{"gpt-image-2.6-flare", "openai_image", "lib-image-2.6-a", "2K", "1:1", map[string]any{"output_format": "gif", "frame_count": 4}},
		{"seedream-5.5", "openai_image", "doubao-seedream-5-5", "2K", "1:1", map[string]any{"background": "transparent"}},
	} {
		t.Run(tc.model, func(t *testing.T) {
			body := map[string]any{"prompt": "a green dinosaur", "model": tc.model}
			for key, value := range tc.fields {
				body[key] = value
			}
			ctx := map[string]any{"model": tc.model, "body": map[string]any{"kind": "json", "value": body}, "baseUrl": "https://lib.example", "apiKey": "key"}
			value, err := plugin.Engine.CallPath(t.Context(), "protocols", []string{tc.protocol, "decodeRequest"}, ctx)
			require.NoError(t, err)
			intent := any2APIObject(t, value)
			ctx["action"], ctx["requestBody"] = intent["action"], intent["requestBody"]
			value, err = plugin.Engine.Call(t.Context(), "buildSubmitRequest", ctx)
			require.NoError(t, err)
			request := any2APIObject(t, value)
			assert.Equal(t, "https://lib.example/api/v1/tasks/json", request["url"])
			payload := request["body"].(map[string]any)
			assert.Equal(t, tc.capability, payload["capability_id"])
			assert.Equal(t, tc.capability, payload["model"])
			assert.Equal(t, tc.resolution, payload["resolution"])
			assert.Equal(t, tc.ratio, payload["ratio"])
			for key, value := range tc.fields {
				if key != "seconds" && key != "extra" {
					if n, ok := value.(int); ok {
						value = float64(n)
					}
					assert.Equal(t, value, payload["extra"].(map[string]any)[key])
				}
			}
			assert.NotContains(t, payload, "duration")
		})
	}
}
