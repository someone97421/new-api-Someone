package jsplugin

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/dto"
	pluginruntime "github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/pluginkit"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	kitdto "github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

func replaceTaskRequestBody(request pluginruntime.RouteRequestContext, policy *kitdto.BodyTextReplacement) (pluginruntime.RouteRequestContext, error) {
	if policy == nil || !policy.Enabled || len(policy.Rules) == 0 {
		return request, nil
	}
	if err := policy.Validate(); err != nil {
		return request, err
	}
	body, ok := request.Body.(map[string]any)
	if !ok {
		return request, fmt.Errorf("task request body is unavailable for text replacement")
	}
	body = maps.Clone(body)
	switch body["kind"] {
	case string(pluginruntime.BodyJSON):
		text := request.BodyText
		if len(text) == 0 {
			var err error
			text, err = common.Marshal(body["value"])
			if err != nil {
				return request, err
			}
		}
		replaced, err := common.ReplaceJSONBodyText(text, policy)
		if err != nil {
			return request, err
		}
		var value any
		if err := common.Unmarshal(replaced, &value); err != nil {
			return request, err
		}
		body["value"] = value
		request.BodyText = replaced
		request.RequestBody = value
	case string(pluginruntime.BodyMultipart), string(pluginruntime.BodyForm):
		fields, ok := body["fields"].(map[string][]string)
		if !ok {
			return request, fmt.Errorf("task text fields are unavailable for replacement")
		}
		replaced := make(map[string][]string, len(fields))
		for key, values := range fields {
			entries := make([]string, len(values))
			for i, value := range values {
				entries[i] = policy.Replace(value)
			}
			replaced[key] = entries
		}
		body["fields"] = replaced
		request.RequestBody = replaced
	default:
		return request, fmt.Errorf("task request body does not support text replacement")
	}
	request.Body = body
	return request, nil
}

func (a *TaskAdaptor) decodeChannelRequest(c *gin.Context, info *relaycommon.RelayInfo) *dto.TaskError {
	invalid := func(err error) *dto.TaskError {
		return service.TaskErrorWrapperLocal(err, "plugin_request_invalid", http.StatusBadRequest)
	}
	var (
		request pluginruntime.RouteRequestContext
		decoded pluginkit.DecodedRequest
		err     error
	)
	policy := info.ChannelSetting.BodyTextReplacement
	decodeCtx := context.WithoutCancel(c.Request.Context())
	if value, exists := c.Get(pluginruntime.ContextKeyPinnedEndpoint); exists {
		pinned, ok := value.(pluginruntime.PinnedEndpoint)
		if !ok || pinned.Plugin != a.plugin {
			return nil
		}
		value, exists = c.Get(pluginruntime.ContextKeyProtocolRequest)
		protocol, ok := value.(pluginruntime.ProtocolRequestContext)
		if !exists || !ok {
			return nil
		}
		request, err = replaceTaskRequestBody(protocol.RouteRequestContext, policy)
		if err != nil {
			return invalid(err)
		}
		protocol.RouteRequestContext = request
		if pinned.Protocol == pluginruntime.ProtocolOpenAIImage {
			protocol, err = applyImageProtocolParamOverride(protocol, info)
			if err != nil {
				taskErr := service.TaskErrorWrapperLocal(err, "channel_param_override_invalid", http.StatusBadRequest)
				taskErr.NoRetry = true
				if fixed, ok := relaycommon.AsParamOverrideReturnError(err); ok {
					taskErr.Code, taskErr.Message = fixed.Code, fixed.Message
					taskErr.StatusCode, taskErr.NoRetry = fixed.StatusCode, fixed.SkipRetry
				}
				return taskErr
			}
			request = protocol.RouteRequestContext
			c.Set(pluginruntime.ContextKeyEffectiveImageRequest, protocol)
		}
		protocol.UpstreamModel = info.UpstreamModelName
		decoded, err = a.plugin.CallProtocolDecode(decodeCtx, 0, pinned.Protocol, protocol)
	} else if value, exists := c.Get(pluginruntime.ContextKeyPinnedRoute); exists {
		if policy == nil || !policy.Enabled || len(policy.Rules) == 0 {
			return nil
		}
		pinned, ok := value.(pluginruntime.PinnedRoute)
		if !ok || pinned.Plugin != a.plugin {
			return nil
		}
		value, _ = c.Get(pluginruntime.ContextKeyRouteRequest)
		original, ok := value.(pluginruntime.RouteRequestContext)
		if !ok {
			return invalid(fmt.Errorf("task native context is unavailable"))
		}
		original.Params = pluginruntime.RouteParams(c.Params, pinned.Route)
		request, err = replaceTaskRequestBody(original, policy)
		if err != nil {
			return invalid(err)
		}
		decoded, err = a.plugin.CallRouteDecode(decodeCtx, 0, pinned.Route.Decode, request)
	} else {
		return nil
	}
	if err != nil {
		return invalid(err)
	}
	resolved := decoded.Result
	if resolved["kind"] != "submit" {
		return invalid(fmt.Errorf("final task plugin decoder must return a submit intent"))
	}
	model, ok := resolved["model"].(string)
	if !ok || (!strings.EqualFold(model, info.OriginModelName) && !strings.EqualFold(model, info.ChannelRequestModel())) {
		return invalid(fmt.Errorf("final task plugin decoder rejected the pinned model"))
	}
	if _, forbidden := resolved["renderer"]; forbidden {
		return invalid(fmt.Errorf("decoder must not return renderer"))
	}
	if policy != nil && policy.Enabled {
		if ids, present := resolved["originTaskIds"]; present {
			encoded, err := common.Marshal(ids)
			if err != nil {
				return invalid(err)
			}
			var taskIDs []string
			if err := common.Unmarshal(encoded, &taskIDs); err != nil {
				return invalid(err)
			}
			for _, id := range taskIDs {
				owned := false
				if info.TaskRelayInfo != nil {
					for _, task := range info.OriginTasks {
						owned = owned || task.TaskID == id
					}
				}
				if !owned {
					return invalid(fmt.Errorf("body text replacement changed a pinned origin task"))
				}
			}
		}
	}
	body := request.RequestBody
	if replacement, present := resolved["requestBody"]; present {
		body = replacement
	}
	c.Set("task_request", body)
	c.Set(pluginruntime.ContextKeyRequestBodyText, decoded.RequestBodyText)
	if action, ok := resolved["action"].(string); ok && strings.TrimSpace(action) != "" {
		c.Set("task_action", action)
		info.Action = action
	}
	return nil
}
