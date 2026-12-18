package plugins_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMagnificReverseModel3D(t *testing.T) {
	plugin := any2APIPlugin(t, "magnific-reverse")
	ctx := t.Context()
	value, err := plugin.Engine.CallPath(ctx, "native", []string{"createTask"}, map[string]any{
		"body": map[string]any{
			"kind": "multipart",
			"fields": map[string][]string{
				"capability_id": {"magnific-image-to-3d"},
				"extra_json":    {`{"image_views":["front","left"],"rig":false}`},
			},
			"files": []any{
				map[string]any{"field": "references", "ref": "request_file:references", "filename": "front.png"},
				map[string]any{"field": "references", "ref": "request_file:references#1", "filename": "left.webp"},
			},
		},
	})
	require.NoError(t, err)
	intent := any2APIObject(t, value)
	assert.Equal(t, "tripo-v31", intent["model"])
	driver := map[string]any{
		"model": intent["model"], "action": intent["action"], "requestBody": intent["requestBody"],
		"baseUrl": "https://hub.example/magnific/native", "apiKey": "key",
	}
	value, err = plugin.Engine.Call(ctx, "buildSubmitRequest", driver)
	require.NoError(t, err)
	parts := any2APIObject(t, value)["parts"]
	assert.Contains(t, parts, map[string]any{"name": "capability_id", "value": "magnific-image-to-3d"})
	assert.Contains(t, parts, map[string]any{"name": "references", "fileRef": "request_file:references#1", "filename": "left.webp"})
	var extraJSON string
	for _, item := range parts.([]any) {
		part := item.(map[string]any)
		if part["name"] == "extra_json" {
			extraJSON, _ = part["value"].(string)
		}
	}
	require.NotEmpty(t, extraJSON)
	assert.JSONEq(t, `{"image_views":["front","left"],"rig":false}`, extraJSON)
	value, err = plugin.Engine.Call(ctx, "extractUsage", driver)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"model_count": float64(1)}, any2APIObject(t, value))

	for _, model := range []string{"meshy-7.1", "tripo-p1"} {
		value, err = plugin.Engine.CallPath(ctx, "protocols", []string{"openai_responses", "decodeRequest"}, map[string]any{
			"model": model, "body": map[string]any{"kind": "json", "value": map[string]any{"model": model, "input": "A fox"}},
		})
		require.NoError(t, err)
		intent = any2APIObject(t, value)
		driver["model"], driver["requestBody"] = model, intent["requestBody"]
		value, err = plugin.Engine.Call(ctx, "buildSubmitRequest", driver)
		if model == "tripo-p1" {
			require.ErrorContains(t, err, "不支持文生 3D")
			continue
		}
		require.NoError(t, err)
		payload := any2APIObject(t, any2APIObject(t, value)["body"])
		assert.Equal(t, "A fox", payload["prompt"])
		assert.Equal(t, map[string]any{"input_mode": "text"}, payload["extra"])
	}

	body := map[string]any{"ok": true, "data": map[string]any{
		"id": "private", "status": "success", "images": []any{
			map[string]any{"media_type": "model", "format": "glb", "local_path": "/files/outputs/private/model.glb"},
			map[string]any{"media_type": "model", "format": "glb", "local_path": "/files/outputs/private/model-lowpoly.glb"},
		},
	}}
	value, err = plugin.Engine.Call(ctx, "parseTaskResult", driver, body)
	require.NoError(t, err)
	result := any2APIObject(t, value)
	assert.Equal(t, "SUCCESS", result["status"])
	value, err = plugin.Engine.Call(ctx, "extractUsageOnComplete", driver, result, body)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"model_count": float64(1)}, any2APIObject(t, value))
	task := map[string]any{"task_id": "public", "status": "SUCCESS", "data": body}
	value, err = plugin.Engine.Call(ctx, "listArtifacts", task)
	require.NoError(t, err)
	assert.Equal(t, []any{
		map[string]any{"key": "file_0", "type": "file", "mimeType": "model/gltf-binary"},
		map[string]any{"key": "file_1", "type": "file", "mimeType": "model/gltf-binary"},
	}, value)
	artifacts := map[string]any{"artifacts": map[string]any{
		"file_0": map[string]any{"url": "https://gateway.example/signed/primary"},
		"file_1": map[string]any{"url": "https://gateway.example/signed/preview"},
	}}
	value, err = plugin.Engine.CallPath(ctx, "protocols", []string{"openai_responses", "renderFinal"}, artifacts, task)
	require.NoError(t, err)
	content := any2APIObject(t, any2APIObject(t, value)["output"].([]any)[0])["content"].([]any)
	assert.Equal(t, "https://gateway.example/signed/preview", any2APIObject(t, content[1])["text"])
	value, err = plugin.Engine.CallPath(ctx, "native", []string{"taskView"}, artifacts, task)
	require.NoError(t, err)
	projected := any2APIObject(t, value)
	assert.Equal(t, "public", any2APIObject(t, projected["data"])["id"])
	driver["upstreamTaskId"], driver["artifactKey"], driver["clientRequest"] = "private", "file_1", map[string]any{"method": "HEAD"}
	driver["data"] = body
	value, err = plugin.Engine.Call(ctx, "buildContentRequest", driver)
	require.NoError(t, err)
	assert.Equal(t, "https://hub.example/magnific/native/files/outputs/private/model-lowpoly.glb", any2APIObject(t, value)["url"])
	driver["data"], driver["upstreamTaskId"], driver["upstream"] = projected, "public", map[string]any{"kind": "new_api"}
	value, err = plugin.Engine.Call(ctx, "buildContentRequest", driver)
	require.NoError(t, err)
	assert.Equal(t, "https://hub.example/magnific/native/v1/tasks/public/artifacts/file_1/content", any2APIObject(t, value)["url"])
}

func TestMagnificReverseImageCountUsesProviderField(t *testing.T) {
	plugin := any2APIPlugin(t, "magnific-reverse")
	for _, count := range []int{3, 5} {
		value, err := plugin.Engine.CallPath(t.Context(), "protocols", []string{"openai_image", "decodeRequest"}, map[string]any{
			"model": "gpt-image-2.6", "body": map[string]any{"kind": "json", "value": map[string]any{"prompt": "A fox", "n": count}},
		})
		require.NoError(t, err)
		intent := any2APIObject(t, value)
		driver := map[string]any{
			"model": intent["model"], "action": intent["action"], "requestBody": intent["requestBody"],
			"baseUrl": "https://magnific.example", "apiKey": "key",
		}
		value, err = plugin.Engine.Call(t.Context(), "buildSubmitRequest", driver)
		if count == 5 {
			require.ErrorContains(t, err, "1 到 4")
			continue
		}
		require.NoError(t, err)
		payload := any2APIObject(t, any2APIObject(t, value)["body"])
		assert.Equal(t, "gpt-2-6", payload["model"])
		assert.Equal(t, map[string]any{"numberOfImages": float64(3)}, payload["extra"])
		value, err = plugin.Engine.Call(t.Context(), "extractUsage", driver)
		require.NoError(t, err)
		assert.Equal(t, map[string]any{"image_count": float64(3)}, any2APIObject(t, value))
	}
}
