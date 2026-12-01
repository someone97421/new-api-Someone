package controller

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	pluginruntime "github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/plugins"
	"github.com/QuantumNous/new-api/relay"
	taskplugin "github.com/QuantumNous/new-api/relay/channel/task/jsplugin"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	kitdto "github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestServeTaskPluginProtocolWaitsForDurableSubmissionBeforeWriting(t *testing.T) {
	pinned := compilePluginProtocolTestEndpoint(t, "durable-barrier", `
		export const protocols = {openai_responses: {
			renderEvents: function() { return {events: [], done: false}; },
			renderFinal: function() { return {}; }
		}};
	`)
	c, recorder := newPluginProtocolTestContext(true, false)
	submitStarted := make(chan struct{})
	releaseSubmit := make(chan struct{})
	done := make(chan struct{})

	deps := pluginProtocolTestDeps()
	deps.submit = func(_ *gin.Context, info *relaycommon.RelayInfo) (*taskSubmissionOutcome, *dto.TaskError) {
		close(submitStarted)
		<-releaseSubmit
		return pluginProtocolTestOutcome(info, pinned.Plugin.Meta.Key, "task_durable", map[string]any{
			"must_not": "be_written",
		}), nil
	}
	deps.loadTask = func(context.Context, int, constant.TaskPlatform, string) (*model.Task, bool, error) {
		return nil, false, errors.New("observation failed after durable barrier")
	}

	go func() {
		defer close(done)
		serveTaskPluginProtocol(c, pinned, deps)
	}()
	select {
	case <-submitStarted:
	case <-time.After(2 * time.Second):
		require.FailNow(t, "submission did not start")
	}

	assert.Empty(t, recorder.Header().Get("Content-Type"))
	assert.Empty(t, recorder.Body.String())
	assert.False(t, recorder.Flushed)

	close(releaseSubmit)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		require.FailNow(t, "protocol handler did not finish")
	}
	assert.Equal(t, "text/event-stream", recorder.Header().Get("Content-Type"))
	assert.Contains(t, recorder.Body.String(), "event: response.created\n")
	assert.NotContains(t, recorder.Body.String(), "must_not")
}

func TestServeTaskPluginProtocolDisconnectDuringSubmissionFinishesDurableWithoutWriting(t *testing.T) {
	pinned := compilePluginProtocolTestEndpoint(t, "disconnect-during-submit", `
		export const protocols = {openai_responses: {
			renderEvents: function() { return {events: [], done: false}; },
			renderFinal: function() { return {}; }
		}};
	`)
	c, recorder := newPluginProtocolTestContext(true, true)
	requestContext, cancel := context.WithCancel(c.Request.Context())
	c.Request = c.Request.WithContext(requestContext)
	submitStarted := make(chan struct{})
	checkSubmissionContext := make(chan struct{})
	submissionContextActive := make(chan struct{})
	releaseSubmit := make(chan struct{})
	observationStarted := make(chan struct{}, 1)
	done := make(chan struct{})
	deps := pluginProtocolTestDeps()
	deps.submit = func(c *gin.Context, info *relaycommon.RelayInfo) (*taskSubmissionOutcome, *dto.TaskError) {
		close(submitStarted)
		<-checkSubmissionContext
		select {
		case <-c.Request.Context().Done():
			return nil, service.TaskErrorWrapperLocal(c.Request.Context().Err(), "request_cancelled", http.StatusRequestTimeout)
		default:
			close(submissionContextActive)
		}
		<-releaseSubmit
		return pluginProtocolTestOutcome(info, pinned.Plugin.Meta.Key, "task_disconnect_durable", nil), nil
	}
	deps.loadTask = func(context.Context, int, constant.TaskPlatform, string) (*model.Task, bool, error) {
		observationStarted <- struct{}{}
		return nil, false, errors.New("observation must not start after disconnect")
	}

	go func() {
		defer close(done)
		serveTaskPluginProtocol(c, pinned, deps)
	}()
	select {
	case <-submitStarted:
	case <-time.After(2 * time.Second):
		require.FailNow(t, "submission did not start")
	}
	cancel()
	close(checkSubmissionContext)
	select {
	case <-submissionContextActive:
	case <-time.After(2 * time.Second):
		require.FailNow(t, "submission context was canceled with the client")
	}
	select {
	case <-done:
		require.FailNow(t, "protocol handler stopped before submission became durable")
	default:
	}
	close(releaseSubmit)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		require.FailNow(t, "protocol handler did not finish after durable submission")
	}

	assert.Empty(t, recorder.Header().Get("Content-Type"))
	assert.Empty(t, recorder.Body.String())
	assert.False(t, recorder.Flushed)
	select {
	case <-observationStarted:
		require.FailNow(t, "protocol observation started after client disconnect")
	default:
	}
}

func TestServeTaskPluginProtocolDisconnectBeforeDurableBarrierPersistsAndSettlesWithoutRefund(t *testing.T) {
	events := make([]string, 0, 3)
	database := setupTaskSubmissionDatabase(t, true, &events)
	previousLogConsumeEnabled := common.LogConsumeEnabled
	common.LogConsumeEnabled = false
	t.Cleanup(func() { common.LogConsumeEnabled = previousLogConsumeEnabled })

	pinned := compilePluginProtocolTestEndpoint(t, "disconnect-before-durable", `
		export const protocols = {openai_responses: {
			renderEvents: function() { return {events: [], done: false}; },
			renderFinal: function() { return {}; }
		}};
	`)
	c, recorder := newPluginProtocolTestContext(true, true)
	requestContext, cancel := context.WithCancel(c.Request.Context())
	c.Request = c.Request.WithContext(requestContext)
	billing := &taskSubmissionTestBilling{events: &events}
	submitStarted := make(chan struct{})
	releaseSubmit := make(chan struct{})
	observationStarted := make(chan struct{}, 1)
	done := make(chan struct{})

	deps := pluginProtocolTestDeps()
	deps.submit = func(c *gin.Context, info *relaycommon.RelayInfo) (*taskSubmissionOutcome, *dto.TaskError) {
		info.Billing = billing
		info.TaskRelayInfo.PublicTaskID = "task_disconnect_persisted"
		info.TaskRelayInfo.LockedChannel = &model.Channel{
			Id:   1,
			Type: constant.ChannelTypeTaskPlugin,
			Name: "disconnect-before-durable",
		}
		info.ChannelMeta = &relaycommon.ChannelMeta{
			ChannelId:   1,
			ChannelType: constant.ChannelTypeTaskPlugin,
		}
		return executeTaskSubmissionWith(c, info, func(*gin.Context, *relaycommon.RelayInfo) (*relay.TaskSubmitResult, *dto.TaskError) {
			close(submitStarted)
			<-releaseSubmit
			return &relay.TaskSubmitResult{
				UpstreamTaskID: "upstream_disconnect_persisted",
				Platform:       constant.TaskPlatform(pinned.Plugin.Meta.Key),
				Quota:          7,
			}, nil
		})
	}
	deps.loadTask = func(context.Context, int, constant.TaskPlatform, string) (*model.Task, bool, error) {
		observationStarted <- struct{}{}
		return nil, false, errors.New("observation must not start after disconnect")
	}

	go func() {
		defer close(done)
		serveTaskPluginProtocol(c, pinned, deps)
	}()
	select {
	case <-submitStarted:
	case <-time.After(2 * time.Second):
		require.FailNow(t, "submission did not start")
	}
	cancel()
	close(releaseSubmit)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		require.FailNow(t, "detached submission did not finish")
	}

	assert.Equal(t, []string{"reserve", "insert", "settle"}, events)
	assert.Zero(t, billing.refunds)
	var persisted model.Task
	require.NoError(t, database.Where("task_id = ?", "task_disconnect_persisted").First(&persisted).Error)
	assert.Equal(t, model.TaskStatus(model.TaskStatusNotStart), persisted.Status)
	assert.Equal(t, 7, persisted.Quota)
	assert.Equal(t, "upstream_disconnect_persisted", persisted.PrivateData.UpstreamTaskID)
	assert.Empty(t, recorder.Header().Get("Content-Type"))
	assert.Empty(t, recorder.Body.String())
	assert.False(t, recorder.Flushed)
	select {
	case <-observationStarted:
		require.FailNow(t, "protocol observation started after client disconnect")
	default:
	}
}

func TestServeTaskPluginProtocolDisconnectDuringTerminalSettlementStopsOnlyObservation(t *testing.T) {
	pinned := compilePluginProtocolTestEndpoint(t, "disconnect-terminal-settlement", `
		export const protocols = {openai_responses: {
			renderEvents: function() { return {events: [], done: false}; },
			renderFinal: function() { return {}; }
		}};
	`)

	previousDB := model.DB
	previousMemoryCache := common.MemoryCacheEnabled
	database, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, database.AutoMigrate(&model.Channel{}, &model.Task{}))
	model.DB = database
	common.MemoryCacheEnabled = false
	t.Cleanup(func() {
		model.DB = previousDB
		common.MemoryCacheEnabled = previousMemoryCache
	})
	baseURL := "https://example.com"
	channel := model.Channel{
		Type:    constant.ChannelTypeTaskPlugin,
		Name:    "terminal-settlement",
		Key:     "test-key",
		BaseURL: &baseURL,
		Status:  common.ChannelStatusEnabled,
	}
	require.NoError(t, database.Create(&channel).Error)
	task := model.Task{
		TaskID:    "task_terminal_disconnect",
		Platform:  constant.TaskPlatform(pinned.Plugin.Meta.Key),
		UserId:    71,
		ChannelId: channel.Id,
		Quota:     10,
		Status:    model.TaskStatusSubmitted,
		PrivateData: model.TaskPrivateData{
			UpstreamTaskID: "upstream-terminal",
		},
	}
	require.NoError(t, database.Create(&task).Error)

	c, recorder := newPluginProtocolTestContext(true, true)
	requestContext, cancel := context.WithCancel(c.Request.Context())
	c.Request = c.Request.WithContext(requestContext)
	billingEvents := make([]string, 0)
	billing := &taskSubmissionTestBilling{events: &billingEvents}
	observationStarted := make(chan struct{})
	settlementStarted := make(chan struct{})
	releaseSettlement := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-releaseSettlement:
		default:
			close(releaseSettlement)
		}
	})
	pollingDone := make(chan struct{})
	adaptor := &terminalSettlementPollingAdaptor{
		started: settlementStarted,
		release: releaseSettlement,
	}
	previousAdaptorFactory := service.GetTaskAdaptorFunc
	service.GetTaskAdaptorFunc = func(constant.TaskPlatform) service.TaskPollingAdaptor {
		return adaptor
	}
	t.Cleanup(func() { service.GetTaskAdaptorFunc = previousAdaptorFactory })

	deps := pluginProtocolTestDeps()
	deps.submit = func(_ *gin.Context, info *relaycommon.RelayInfo) (*taskSubmissionOutcome, *dto.TaskError) {
		info.Billing = billing
		return &taskSubmissionOutcome{
			Result:    &relay.TaskSubmitResult{},
			Task:      &task,
			RelayInfo: info,
		}, nil
	}
	deps.loadTask = func(ctx context.Context, _ int, _ constant.TaskPlatform, _ string) (*model.Task, bool, error) {
		close(observationStarted)
		<-ctx.Done()
		return nil, false, ctx.Err()
	}
	done := make(chan struct{})

	go func() {
		<-observationStarted
		defer close(pollingDone)
		service.DispatchPlatformUpdate(
			context.Background(),
			task.Platform,
			map[int][]string{channel.Id: {"upstream-terminal"}},
			map[string]*model.Task{"upstream-terminal": &task},
		)
	}()
	go func() {
		defer close(done)
		serveTaskPluginProtocol(c, pinned, deps)
	}()
	select {
	case <-settlementStarted:
	case <-time.After(2 * time.Second):
		require.FailNow(t, "terminal settlement did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		require.FailNow(t, "protocol observation did not stop after terminal disconnect")
	}
	assert.Equal(t, []string{"response.created"}, pluginProtocolTestSSEEventTypes(recorder.Body.String()))
	assert.Zero(t, billing.refunds)

	close(releaseSettlement)
	select {
	case <-pollingDone:
	case <-time.After(2 * time.Second):
		require.FailNow(t, "terminal settlement was canceled with the client observation")
	}

	var persisted model.Task
	require.NoError(t, database.Where("task_id = ?", task.TaskID).First(&persisted).Error)
	assert.Equal(t, model.TaskStatus(model.TaskStatusSuccess), persisted.Status)
	assert.Equal(t, "100%", persisted.Progress)
	assert.Equal(t, 10, persisted.Quota)
	assert.True(t, adaptor.completed)
	assert.Empty(t, billingEvents)
}

type terminalSettlementPollingAdaptor struct {
	started   chan struct{}
	release   chan struct{}
	completed bool
}

func (a *terminalSettlementPollingAdaptor) Init(*relaycommon.RelayInfo) {}

func (a *terminalSettlementPollingAdaptor) FetchTask(string, string, *model.Task, string) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(`{}`)),
	}, nil
}

func (a *terminalSettlementPollingAdaptor) ParseTaskResult(*model.Task, *http.Response, []byte) (*relaycommon.TaskInfo, error) {
	return &relaycommon.TaskInfo{
		Status:   model.TaskStatusSuccess,
		Progress: "100%",
	}, nil
}

func (a *terminalSettlementPollingAdaptor) AdjustBillingOnComplete(task *model.Task, _ *relaycommon.TaskInfo) int {
	close(a.started)
	<-a.release
	a.completed = true
	return task.Quota
}

func TestPluginProtocolBridgeBoundsDatabaseReadBelowHeartbeat(t *testing.T) {
	deps := pluginProtocolBridgeDeps{
		observationTimeout: time.Minute,
		loadTimeout:        10 * time.Second,
		tickInterval:       time.Second,
		heartbeatInterval:  4 * time.Second,
		admissionTimeout:   time.Second,
	}.withDefaults()

	assert.Equal(t, 2*time.Second, deps.loadTimeout)
}

func TestServeTaskPluginProtocolPostDurableObservationFailureUsesCanonicalResponse(t *testing.T) {
	pinned := compilePluginProtocolTestEndpoint(t, "observation-failure", `
		export const protocols = {openai_responses: {
			renderEvents: function() { return {events: [], done: false}; },
			renderFinal: function() { return {}; }
		}};
	`)
	c, recorder := newPluginProtocolTestContext(false, false)
	deps := pluginProtocolTestDeps()
	deps.submit = func(_ *gin.Context, info *relaycommon.RelayInfo) (*taskSubmissionOutcome, *dto.TaskError) {
		return pluginProtocolTestOutcome(info, pinned.Plugin.Meta.Key, "task_observation_failure", nil), nil
	}
	deps.loadTask = func(context.Context, int, constant.TaskPlatform, string) (*model.Task, bool, error) {
		return nil, false, errors.New("database-secret https://database.invalid/?token=hidden")
	}

	serveTaskPluginProtocol(c, pinned, deps)

	assert.Equal(t, http.StatusOK, recorder.Code)
	var response dto.PluginResponsesResponse
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
	assert.Equal(t, "failed", response.Status)
	require.NotNil(t, response.Error)
	assert.Equal(t, "server_error", response.Error.Code)
	assert.Equal(t, "The task could not be observed.", response.Error.Message)
	assert.Equal(t, "queued", response.Metadata["task_status"])
	assert.Equal(t, "/v1/responses/resp_observation_failure", response.Metadata["retrieval_path"])
	assert.NotContains(t, recorder.Body.String(), "secret")
	assert.NotContains(t, recorder.Body.String(), "database.invalid")
}

func TestServeTaskPluginProtocolStreamsPinnedGenerationWithHostFraming(t *testing.T) {
	oldPinned := compilePluginProtocolTestEndpoint(t, "generation-pinned", `
		export const protocols = {openai_responses: {
			renderEvents: function(ctx, task, previousState) {
				if (ctx.stream !== true || ctx.body.value.stream !== true) {
					throw new Error("host did not preserve parsed stream mode");
				}
				if (arguments.length === 2) {
					return {events: [], state: null, done: false};
				}
				if (arguments.length !== 3 || previousState !== null) {
					throw new Error("explicit null state was not supplied on the next tick");
				}
				return {events: [{type: "output", data: "old-generation"}], done: true};
			},
			renderFinal: function() { throw new Error("stream called renderFinal"); }
		}};
	`)
	newPinned := compilePluginProtocolTestEndpoint(t, "generation-pinned", `
		export const protocols = {openai_responses: {
			renderEvents: function() {
				return {events: [{type: "output", data: "new-generation"}], done: true};
			},
			renderFinal: function() { return "new-generation"; }
		}};
	`)
	require.NotSame(t, oldPinned.Plugin.Engine, newPinned.Plugin.Engine)

	c, recorder := newPluginProtocolTestContext(true, true)
	c.Set(pluginruntime.ContextKeyRouteRequest, pluginruntime.RouteRequestContext{
		Path:        "/v1/responses",
		Method:      http.MethodPost,
		RequestBody: map[string]any{"model": "video-model", "stream": false},
	})
	loadCount := 0
	deps := pluginProtocolTestDeps()
	deps.submit = func(_ *gin.Context, info *relaycommon.RelayInfo) (*taskSubmissionOutcome, *dto.TaskError) {
		return pluginProtocolTestOutcome(info, oldPinned.Plugin.Meta.Key, "task_generation", map[string]any{
			"client_response": "ignored",
		}), nil
	}
	deps.loadTask = func(_ context.Context, userID int, platform constant.TaskPlatform, taskID string) (*model.Task, bool, error) {
		loadCount++
		assert.Equal(t, 71, userID)
		assert.Equal(t, constant.TaskPlatform(oldPinned.Plugin.Meta.Key), platform)
		assert.Equal(t, "task_generation", taskID)
		status := model.TaskStatus(model.TaskStatusInProgress)
		if loadCount == 2 {
			status = model.TaskStatus(model.TaskStatusSuccess)
		}
		return &model.Task{
			TaskID:   taskID,
			UserId:   userID,
			Platform: platform,
			Status:   status,
		}, true, nil
	}

	serveTaskPluginProtocol(c, oldPinned, deps)

	assert.Equal(t, 2, loadCount)
	assert.True(t, recorder.Flushed)
	assert.Equal(t, "text/event-stream", recorder.Header().Get("Content-Type"))
	assert.Equal(t, []string{
		"response.created",
		"response.output_item.added",
		"response.content_part.added",
		"response.output_text.delta",
		"response.output_text.done",
		"response.content_part.done",
		"response.output_item.done",
		"response.completed",
	}, pluginProtocolTestSSEEventTypes(recorder.Body.String()))
	assert.True(t, strings.HasPrefix(recorder.Body.String(), "event: response.created\ndata: {"))
	assert.Contains(t, recorder.Body.String(), `"sequence_number":0`)
	assert.Contains(t, recorder.Body.String(), `"sequence_number":7`)
	assert.Contains(t, recorder.Body.String(), "old-generation")
	assert.NotContains(t, recorder.Body.String(), "new-generation")
}

func TestServeTaskPluginProtocolStreamMissingRenderEventsUsesFailureEnvelope(t *testing.T) {
	tests := []struct {
		name   string
		status model.TaskStatus
	}{
		{name: "success", status: model.TaskStatusSuccess},
		{name: "failure", status: model.TaskStatusFailure},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			pinned := compilePluginProtocolTestEndpoint(t, "default-events-"+testCase.name, `
				export const protocols = {openai_responses: {
					renderFinal: function() { throw new Error("stream must not call renderFinal"); }
				}};
			`)
			c, recorder := newPluginProtocolTestContext(true, true)
			deps := pluginProtocolTestDeps()
			deps.submit = func(_ *gin.Context, info *relaycommon.RelayInfo) (*taskSubmissionOutcome, *dto.TaskError) {
				return pluginProtocolTestOutcome(info, pinned.Plugin.Meta.Key, "task_default_events"), nil
			}
			deps.loadTask = func(context.Context, int, constant.TaskPlatform, string) (*model.Task, bool, error) {
				return &model.Task{TaskID: "task_default_events", Platform: constant.TaskPlatform(pinned.Plugin.Meta.Key), UserId: 71, Status: testCase.status}, true, nil
			}

			serveTaskPluginProtocol(c, pinned, deps)

			assert.Equal(t, []string{"response.created", "response.failed"}, pluginProtocolTestSSEEventTypes(recorder.Body.String()))
			assert.NotContains(t, recorder.Body.String(), "stream must not call")
		})
	}
}

func TestServeTaskPluginProtocolStreamInjectsHostArtifactCapabilities(t *testing.T) {
	pinned := compilePluginProtocolTestEndpoint(t, "stream-artifacts", `
		export function listArtifacts(task) {
			if (task.data.output.video_url !== "https://upstream.invalid/video.mp4?secret=hidden") {
				throw new Error("listArtifacts did not receive raw Task.Data");
			}
			return [{key: "video", type: "video", mimeType: "video/mp4"}];
		}
		export function buildContentRequest() {
			throw new Error("rendering must not resolve provider content");
		}
		export const protocols = {openai_responses: {
			renderEvents: function(ctx, task) {
				const artifact = ctx.artifacts && ctx.artifacts.video;
				if (!artifact || artifact.key !== "video" || artifact.type !== "video" ||
					artifact.mimeType !== "video/mp4") {
					throw new Error("host artifact context is invalid");
				}
				return {events: [{type: "output", data: artifact.url}], done: true};
			},
			renderFinal: function() { throw new Error("stream called renderFinal"); }
		}};
	`)
	c, recorder := newPluginProtocolTestContext(true, true)
	deps := pluginProtocolTestDeps()
	deps.submit = func(_ *gin.Context, info *relaycommon.RelayInfo) (*taskSubmissionOutcome, *dto.TaskError) {
		return pluginProtocolTestOutcome(info, pinned.Plugin.Meta.Key, "task_stream_artifact", nil), nil
	}
	task := &model.Task{
		TaskID:   "task_stream_artifact",
		Platform: constant.TaskPlatform(pinned.Plugin.Meta.Key),
		UserId:   71,
		Status:   model.TaskStatusSuccess,
	}
	task.SetData(map[string]any{
		"output": map[string]any{
			"video_url": "https://upstream.invalid/video.mp4?secret=hidden",
		},
	})
	deps.loadTask = func(context.Context, int, constant.TaskPlatform, string) (*model.Task, bool, error) {
		return task, true, nil
	}
	deps.artifactContentURL = func(taskID, artifactKey string) (string, error) {
		assert.Equal(t, "task_stream_artifact", taskID)
		assert.Equal(t, "video", artifactKey)
		return "https://gateway.example/v1/tasks/task_stream_artifact/artifacts/video/content?access=host-capability", nil
	}

	serveTaskPluginProtocol(c, pinned, deps)

	assert.Equal(t, model.TaskStatus(model.TaskStatusSuccess), task.Status)
	assert.Equal(t, []string{
		"response.created",
		"response.output_item.added",
		"response.content_part.added",
		"response.output_text.delta",
		"response.output_text.done",
		"response.content_part.done",
		"response.output_item.done",
		"response.completed",
	}, pluginProtocolTestSSEEventTypes(recorder.Body.String()))
	assert.Contains(t, recorder.Body.String(), "host-capability")
	assert.NotContains(t, recorder.Body.String(), "upstream.invalid")
	assert.NotContains(t, recorder.Body.String(), "secret")
}

func TestTaskPluginProtocolHeartbeatDoesNotDispatchEmptySDKEvent(t *testing.T) {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

	require.NoError(t, writeTaskPluginProtocolHeartbeat(c))

	assert.Equal(t, ": PING\n", recorder.Body.String())
	assert.True(t, recorder.Flushed)
}

func TestServeTaskPluginProtocolNonStreamUsesFinalHookAndHostEnvelope(t *testing.T) {
	pinned := compilePluginProtocolTestEndpoint(t, "final-response", `
		export const protocols = {openai_responses: {
			renderEvents: function() { throw new Error("non-stream called renderEvents"); },
			renderFinal: function(ctx, task) {
				if (ctx.stream !== false || ctx.body.value.stream !== false) {
					throw new Error("host did not preserve parsed non-stream mode");
				}
				return {
					id: "plugin-controlled-id",
					status: "plugin-controlled-status",
					metadata: {plugin_field: "kept", task_id: "plugin-controlled-task"},
					output: [{
						id: "plugin-controlled-item",
						type: "message",
						status: "plugin-controlled-item-status",
						role: "assistant",
						content: [{
							id: "plugin-controlled-content",
							type: "output_text",
							text: task.data.value,
							annotations: [],
							logprobs: []
						}]
					}],
					custom_field: "kept"
				};
			}
		}};
	`)
	c, recorder := newPluginProtocolTestContext(false, false)
	c.Set(pluginruntime.ContextKeyRouteRequest, pluginruntime.RouteRequestContext{
		Path:        "/v1/responses",
		Method:      http.MethodPost,
		RequestBody: map[string]any{"model": "video-model", "stream": true},
	})
	deps := pluginProtocolTestDeps()
	deps.submit = func(_ *gin.Context, info *relaycommon.RelayInfo) (*taskSubmissionOutcome, *dto.TaskError) {
		return pluginProtocolTestOutcome(info, pinned.Plugin.Meta.Key, "task_final", map[string]any{
			"client_response_secret": "must-be-ignored",
		}), nil
	}
	deps.loadTask = func(context.Context, int, constant.TaskPlatform, string) (*model.Task, bool, error) {
		task := &model.Task{
			TaskID:   "task_final",
			Platform: constant.TaskPlatform(pinned.Plugin.Meta.Key),
			UserId:   71,
			Status:   model.TaskStatusSuccess,
		}
		task.SetData(map[string]any{"value": "plugin-semantic-result"})
		return task, true, nil
	}

	serveTaskPluginProtocol(c, pinned, deps)

	assert.Equal(t, http.StatusOK, recorder.Code)
	assert.NotEqual(t, "text/event-stream", recorder.Header().Get("Content-Type"))
	var response dto.PluginResponsesResponse
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
	assert.Equal(t, "resp_final", response.ID)
	assert.Equal(t, "response", response.Object)
	assert.Equal(t, "completed", response.Status)
	assert.Equal(t, "video-model", response.Model)
	assert.Equal(t, "task_final", response.Metadata["task_id"])
	assert.Equal(t, "kept", response.Metadata["plugin_field"])
	require.Len(t, response.Output, 1)
	assert.Equal(t, "item_task_final_0", response.Output[0].ID)
	assert.Equal(t, "completed", response.Output[0].Status)
	require.Len(t, response.Output[0].Content, 1)
	assert.Equal(t, "content_task_final_0_0", response.Output[0].Content[0].ID)
	assert.Equal(t, "plugin-semantic-result", response.Output[0].Content[0].Text)
	assert.Contains(t, recorder.Body.String(), `"custom_field":"kept"`)
	assert.NotContains(t, recorder.Body.String(), "plugin-controlled-id")
	assert.NotContains(t, recorder.Body.String(), "client_response_secret")
}

func TestServeTaskPluginProtocolNonStreamInjectsHostArtifactCapabilities(t *testing.T) {
	pinned := compilePluginProtocolTestEndpoint(t, "final-artifacts", `
		export function listArtifacts() {
			return [{key: "video", type: "video"}];
		}
		export function buildContentRequest() {
			throw new Error("rendering must not resolve provider content");
		}
		export const protocols = {openai_responses: {
			renderEvents: function() { throw new Error("non-stream called renderEvents"); },
			renderFinal: function(ctx) {
				const artifact = ctx.artifacts && ctx.artifacts.video;
				if (!artifact || artifact.key !== "video" || artifact.type !== "video" ||
					Object.prototype.hasOwnProperty.call(artifact, "mimeType")) {
					throw new Error("host artifact context is invalid");
				}
				return {
					output: [{
						type: "message",
						status: "completed",
						role: "assistant",
						content: [{
							type: "output_text",
							text: artifact.url,
							annotations: [],
							logprobs: []
						}]
					}]
				};
			}
		}};
	`)
	c, recorder := newPluginProtocolTestContext(false, false)
	deps := pluginProtocolTestDeps()
	deps.submit = func(_ *gin.Context, info *relaycommon.RelayInfo) (*taskSubmissionOutcome, *dto.TaskError) {
		return pluginProtocolTestOutcome(info, pinned.Plugin.Meta.Key, "task_final_artifact", nil), nil
	}
	task := &model.Task{
		TaskID:   "task_final_artifact",
		Platform: constant.TaskPlatform(pinned.Plugin.Meta.Key),
		UserId:   71,
		Status:   model.TaskStatusSuccess,
	}
	deps.loadTask = func(context.Context, int, constant.TaskPlatform, string) (*model.Task, bool, error) {
		return task, true, nil
	}
	deps.artifactContentURL = func(taskID, artifactKey string) (string, error) {
		assert.Equal(t, "task_final_artifact", taskID)
		assert.Equal(t, "video", artifactKey)
		return "https://gateway.example/v1/tasks/task_final_artifact/artifacts/video/content?access=host-capability", nil
	}

	serveTaskPluginProtocol(c, pinned, deps)

	assert.Equal(t, model.TaskStatus(model.TaskStatusSuccess), task.Status)
	var response dto.PluginResponsesResponse
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
	assert.Equal(t, "completed", response.Status)
	require.Len(t, response.Output, 1)
	require.Len(t, response.Output[0].Content, 1)
	assert.Contains(t, response.Output[0].Content[0].Text, "host-capability")
}

func TestServeTaskPluginProtocolArtifactURLFailureOnlyFailsCurrentRendering(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(strconv.FormatBool(stream), func(t *testing.T) {
			pinned := compilePluginProtocolTestEndpoint(t, "artifact-url-failure-"+strconv.FormatBool(stream), `
				export function listArtifacts() {
					return [{key: "video", type: "video"}];
				}
				export function buildContentRequest() {
					throw new Error("unused");
				}
				export const protocols = {openai_responses: {
					renderEvents: function() {
						return {events: [{type: "output", data: "must-not-render"}], done: true};
					},
					renderFinal: function() {
						return {output: []};
					}
				}};
			`)
			c, recorder := newPluginProtocolTestContext(stream, stream)
			deps := pluginProtocolTestDeps()
			deps.submit = func(_ *gin.Context, info *relaycommon.RelayInfo) (*taskSubmissionOutcome, *dto.TaskError) {
				return pluginProtocolTestOutcome(info, pinned.Plugin.Meta.Key, "task_capability_failure", nil), nil
			}
			task := &model.Task{
				TaskID:   "task_capability_failure",
				Platform: constant.TaskPlatform(pinned.Plugin.Meta.Key),
				UserId:   71,
				Status:   model.TaskStatusSuccess,
			}
			deps.loadTask = func(context.Context, int, constant.TaskPlatform, string) (*model.Task, bool, error) {
				return task, true, nil
			}
			deps.artifactContentURL = func(string, string) (string, error) {
				return "", errors.New("public address is unavailable")
			}

			serveTaskPluginProtocol(c, pinned, deps)

			assert.Equal(t, model.TaskStatus(model.TaskStatusSuccess), task.Status)
			assert.NotContains(t, recorder.Body.String(), "must-not-render")
			assert.NotContains(t, recorder.Body.String(), "public address")
			if stream {
				assert.Equal(t, []string{"response.created", "response.failed"}, pluginProtocolTestSSEEventTypes(recorder.Body.String()))
			} else {
				var response dto.PluginResponsesResponse
				require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
				assert.Equal(t, "failed", response.Status)
				require.NotNil(t, response.Error)
				assert.Equal(t, "server_error", response.Error.Code)
				assert.Equal(t, "completed", response.Metadata["task_status"])
			}
		})
	}
}

func TestServeTaskPluginProtocolNonStreamTaskFailureSkipsFinalHook(t *testing.T) {
	logs := make([]string, 0, 1)
	pinned := compilePluginProtocolTestEndpointWithOptions(t, "failed-final", `
		export const protocols = {openai_responses: {
			renderEvents: function() { return {events: [], done: false}; },
			renderFinal: function() {
				console.log("renderFinal called");
				return {
					output: [{id: "secret-id", content: [{text: "plugin-secret"}]}],
					secret: "https://secret.invalid/"
				};
			}
		}};
	`, pluginruntime.Options{
		Log: func(message string) { logs = append(logs, message) },
	})
	c, recorder := newPluginProtocolTestContext(false, false)
	deps := pluginProtocolTestDeps()
	deps.artifactContentURL = func(string, string) (string, error) {
		require.FailNow(t, "failed tasks must not project artifact URLs")
		return "", nil
	}
	deps.submit = func(_ *gin.Context, info *relaycommon.RelayInfo) (*taskSubmissionOutcome, *dto.TaskError) {
		return pluginProtocolTestOutcome(info, pinned.Plugin.Meta.Key, "task_failed", map[string]any{
			"credential": "client-response-secret",
		}), nil
	}
	deps.loadTask = func(context.Context, int, constant.TaskPlatform, string) (*model.Task, bool, error) {
		task := &model.Task{
			TaskID:     "task_failed",
			Platform:   constant.TaskPlatform(pinned.Plugin.Meta.Key),
			UserId:     71,
			Status:     model.TaskStatusFailure,
			FailReason: "upstream credential at https://secret.invalid/",
		}
		task.SetData(map[string]any{"secret": "database-secret"})
		return task, true, nil
	}

	serveTaskPluginProtocol(c, pinned, deps)

	assert.Equal(t, http.StatusOK, recorder.Code)
	var response dto.PluginResponsesResponse
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
	assert.Equal(t, "failed", response.Status)
	require.NotNil(t, response.Error)
	assert.Equal(t, "server_error", response.Error.Code)
	assert.Equal(t, "The task failed.", response.Error.Message)
	assert.Empty(t, response.Output)
	assert.NotContains(t, recorder.Body.String(), "secret")
	assert.NotContains(t, recorder.Body.String(), "credential")
	assert.Empty(t, logs)
}

func TestServeTaskPluginProtocolStreamTaskFailureSuppressesPluginAndDatabaseDetails(t *testing.T) {
	pinned := compilePluginProtocolTestEndpoint(t, "failed-stream", `
		export const protocols = {openai_responses: {
			renderEvents: function() {
				return {
					events: [{type: "output", data: "plugin-secret https://plugin.invalid/?key=hidden"}],
					done: true
				};
			},
			renderFinal: function() { return "unused-secret"; }
		}};
	`)
	c, recorder := newPluginProtocolTestContext(true, false)
	deps := pluginProtocolTestDeps()
	deps.artifactContentURL = func(string, string) (string, error) {
		require.FailNow(t, "failed tasks must not project artifact URLs")
		return "", nil
	}
	deps.submit = func(_ *gin.Context, info *relaycommon.RelayInfo) (*taskSubmissionOutcome, *dto.TaskError) {
		return pluginProtocolTestOutcome(info, pinned.Plugin.Meta.Key, "task_stream_failed", nil), nil
	}
	deps.loadTask = func(context.Context, int, constant.TaskPlatform, string) (*model.Task, bool, error) {
		task := &model.Task{
			TaskID:     "task_stream_failed",
			Platform:   constant.TaskPlatform(pinned.Plugin.Meta.Key),
			UserId:     71,
			Status:     model.TaskStatusFailure,
			FailReason: "database-secret https://database.invalid/?token=hidden",
		}
		task.SetData(map[string]any{"secret": "private-result"})
		return task, true, nil
	}

	serveTaskPluginProtocol(c, pinned, deps)

	assert.Equal(t, []string{"response.created", "response.failed"}, pluginProtocolTestSSEEventTypes(recorder.Body.String()))
	assert.Contains(t, recorder.Body.String(), `"code":"server_error"`)
	assert.Contains(t, recorder.Body.String(), `"message":"The task failed."`)
	assert.Contains(t, recorder.Body.String(), `"task_status":"failed"`)
	assert.NotContains(t, recorder.Body.String(), "secret")
	assert.NotContains(t, recorder.Body.String(), "invalid")
	assert.NotContains(t, recorder.Body.String(), "hidden")
}

func TestServeTaskPluginProtocolRejectsUnsupportedProtocolBeforeSubmission(t *testing.T) {
	pinned := compilePluginProtocolTestEndpoint(t, "unsupported-protocol", `
		export const protocols = {openai_responses: {
			renderEvents: function() { return {events: [], done: false}; },
			renderFinal: function() { return {}; }
		}};
	`)
	pinned.Protocol = "unsupported"
	c, recorder := newPluginProtocolTestContext(false, false)
	c.Set(pluginruntime.ContextKeyProtocolRequest, pluginruntime.ProtocolRequestContext{
		RouteRequestContext: pluginruntime.RouteRequestContext{
			Path:        "/v1/videos",
			Method:      http.MethodPost,
			RequestBody: map[string]any{"model": "video-model"},
		},
		Protocol: pinned.Protocol,
	})
	submitted := false
	deps := pluginProtocolTestDeps()
	deps.submit = func(*gin.Context, *relaycommon.RelayInfo) (*taskSubmissionOutcome, *dto.TaskError) {
		submitted = true
		return nil, nil
	}

	serveTaskPluginProtocol(c, pinned, deps)

	assert.False(t, submitted)
	assert.Equal(t, http.StatusNotImplemented, recorder.Code)
	assert.Contains(t, recorder.Body.String(), `"code":"task_protocol_not_available"`)
}

func TestServeTaskPluginProtocolRejectsObservationAdmissionBeforeSubmission(t *testing.T) {
	pinned := compilePluginProtocolTestEndpoint(t, "admission-limit", `
		export const protocols = {openai_responses: {
			renderEvents: function() { return {events: [], done: false}; },
			renderFinal: function() { return {}; }
		}};
	`)
	for _, stream := range []bool{false, true} {
		t.Run(map[bool]string{false: "non-stream", true: "stream"}[stream], func(t *testing.T) {
			c, recorder := newPluginProtocolTestContext(stream, stream)
			submitted := false
			deps := pluginProtocolTestDeps()
			deps.admissions = newPluginProtocolObservationLimiter(pluginProtocolObservationLimits{
				global:    0,
				perPlugin: 1,
				perUser:   1,
				perToken:  1,
			})
			deps.submit = func(*gin.Context, *relaycommon.RelayInfo) (*taskSubmissionOutcome, *dto.TaskError) {
				submitted = true
				return nil, nil
			}

			serveTaskPluginProtocol(c, pinned, deps)

			assert.False(t, submitted)
			assert.Equal(t, http.StatusTooManyRequests, recorder.Code)
			assert.Contains(t, recorder.Body.String(), `"code":"rate_limit_exceeded"`)
			assert.NotEqual(t, "text/event-stream", recorder.Header().Get("Content-Type"))
		})
	}
}

func TestServeTaskPluginProtocolBackgroundNonStreamReturnsPendingWithoutObservation(t *testing.T) {
	pinned := compilePluginProtocolTestEndpoint(t, "background-create", `
		export const protocols = {openai_responses: {
			renderEvents: function() { throw new Error("background create called renderEvents"); },
			renderFinal: function() { throw new Error("background create called renderFinal"); }
		}};
	`)
	c, recorder := newPluginProtocolTestContext(false, false)
	setProtocolRequestBackground(c, true)
	loadCalls := 0
	deps := pluginProtocolTestDeps()
	deps.submit = func(_ *gin.Context, info *relaycommon.RelayInfo) (*taskSubmissionOutcome, *dto.TaskError) {
		return pluginProtocolTestOutcome(info, pinned.Plugin.Meta.Key, "task_background", nil), nil
	}
	deps.loadTask = func(context.Context, int, constant.TaskPlatform, string) (*model.Task, bool, error) {
		loadCalls++
		return nil, false, errors.New("observation must not start for background create")
	}

	serveTaskPluginProtocol(c, pinned, deps)

	assert.Equal(t, 0, loadCalls)
	assert.Equal(t, http.StatusOK, recorder.Code)
	var response map[string]any
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
	assert.Equal(t, "resp_background", response["id"])
	assert.Equal(t, "response", response["object"])
	assert.Equal(t, "queued", response["status"])
	assert.Equal(t, true, response["background"])
	assert.Nil(t, response["completed_at"])
	assert.Nil(t, response["error"])
	assert.Nil(t, response["usage"])
	assert.Empty(t, response["output"])
	metadata, ok := response["metadata"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "task_background", metadata["task_id"])
	assert.Equal(t, "queued", metadata["task_status"])
	assert.Equal(t, "/v1/responses/resp_background", metadata["retrieval_path"])
	assert.NotEqual(t, "text/event-stream", recorder.Header().Get("Content-Type"))
}

func TestServeTaskPluginProtocolBackgroundStreamEntersObservation(t *testing.T) {
	pinned := compilePluginProtocolTestEndpoint(t, "background-stream", `
		export const protocols = {openai_responses: {
			renderEvents: function() { return {events: [{type: "output", data: "streamed"}], done: true}; },
			renderFinal: function() { throw new Error("stream called renderFinal"); }
		}};
	`)
	c, recorder := newPluginProtocolTestContext(true, true)
	setProtocolRequestBackground(c, true)
	loadCalls := 0
	deps := pluginProtocolTestDeps()
	deps.submit = func(_ *gin.Context, info *relaycommon.RelayInfo) (*taskSubmissionOutcome, *dto.TaskError) {
		return pluginProtocolTestOutcome(info, pinned.Plugin.Meta.Key, "task_background_stream", nil), nil
	}
	deps.loadTask = func(context.Context, int, constant.TaskPlatform, string) (*model.Task, bool, error) {
		loadCalls++
		return &model.Task{
			TaskID:   "task_background_stream",
			Platform: constant.TaskPlatform(pinned.Plugin.Meta.Key),
			UserId:   71,
			Status:   model.TaskStatusSuccess,
		}, true, nil
	}

	serveTaskPluginProtocol(c, pinned, deps)

	assert.Greater(t, loadCalls, 0)
	assert.Equal(t, []string{
		"response.created",
		"response.output_item.added",
		"response.content_part.added",
		"response.output_text.delta",
		"response.output_text.done",
		"response.content_part.done",
		"response.output_item.done",
		"response.completed",
	}, pluginProtocolTestSSEEventTypes(recorder.Body.String()))
}

func TestRetrieveTaskPluginResponsePendingSkipsRenderFinal(t *testing.T) {
	logs := make([]string, 0, 1)
	pinned := compilePluginProtocolRetrieveEndpoint(t, "retrieve-pending", `
		export const protocols = {openai_responses: {
			renderEvents: function() { throw new Error("retrieve pending called renderEvents"); },
			renderFinal: function() {
				console.log("renderFinal called");
				return {};
			}
		}};
	`, logsAppender(&logs))
	c, recorder := newPluginProtocolRetrieveContext("resp_retrieve_pending")
	deps := pluginProtocolRetrieveDeps(pinned, &model.Task{
		TaskID:   "task_retrieve_pending",
		Platform: constant.TaskPlatform(pinned.Plugin.Meta.Key),
		UserId:   71,
		Status:   model.TaskStatusInProgress,
		PrivateData: model.TaskPrivateData{
			ResponsesBackground: true,
		},
		Properties: model.Properties{OriginModelName: "video-model"},
		CreatedAt:  1_710_000_000,
	}, true, nil)

	retrieveTaskPluginResponse(c, deps)

	assert.Empty(t, logs)
	assert.Equal(t, http.StatusOK, recorder.Code)
	var response map[string]any
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
	assert.Equal(t, "resp_retrieve_pending", response["id"])
	assert.Equal(t, "in_progress", response["status"])
	assert.Equal(t, "video-model", response["model"])
	assert.Equal(t, true, response["background"])
	assert.Nil(t, response["completed_at"])
	assert.Empty(t, response["output"])
	metadata, ok := response["metadata"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "/v1/responses/resp_retrieve_pending", metadata["retrieval_path"])
}

func TestRetrieveTaskPluginResponseEchoesOriginModelName(t *testing.T) {
	pinned := compilePluginProtocolRetrieveEndpoint(t, "retrieve-alias-echo", `
		export const protocols = {openai_responses: {
			renderEvents: function() { throw new Error("pending retrieve called renderEvents"); },
			renderFinal: function() { throw new Error("pending retrieve called renderFinal"); }
		}};
	`, pluginruntime.Options{})
	c, recorder := newPluginProtocolRetrieveContext("resp_retrieve_alias")
	deps := pluginProtocolRetrieveDeps(pinned, &model.Task{
		TaskID:     "task_retrieve_alias",
		Platform:   constant.TaskPlatform(pinned.Plugin.Meta.Key),
		UserId:     71,
		Status:     model.TaskStatusInProgress,
		Properties: model.Properties{OriginModelName: "alias-model"},
		CreatedAt:  1_710_000_000,
	}, true, nil)

	retrieveTaskPluginResponse(c, deps)

	assert.Equal(t, http.StatusOK, recorder.Code)
	var response map[string]any
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
	assert.Equal(t, "alias-model", response["model"])
}

func TestRetrieveTaskPluginResponseHidesDiscardedResult(t *testing.T) {
	pinned := compilePluginProtocolRetrieveEndpoint(t, "retrieve-discarded", `
		export const protocols = {openai_responses: {
			renderEvents: function() { throw new Error("discarded retrieve called renderEvents"); },
			renderFinal: function() { throw new Error("discarded retrieve called renderFinal"); }
		}};
	`, pluginruntime.Options{})
	c, recorder := newPluginProtocolRetrieveContext("resp_retrieve_discarded")
	deps := pluginProtocolRetrieveDeps(pinned, &model.Task{
		TaskID:      "task_retrieve_discarded",
		Platform:    constant.TaskPlatform(pinned.Plugin.Meta.Key),
		UserId:      71,
		Status:      model.TaskStatusSuccess,
		PrivateData: model.TaskPrivateData{ResultDiscarded: true},
		CreatedAt:   1_710_000_000,
	}, true, nil)

	retrieveTaskPluginResponse(c, deps)

	assert.Equal(t, http.StatusNotFound, recorder.Code)
	assert.Contains(t, recorder.Body.String(), `"not_found"`)
}

func TestRetrieveTaskPluginResponseSuccessRendersFinal(t *testing.T) {
	logs := make([]string, 0, 1)
	pinned := compilePluginProtocolRetrieveEndpoint(t, "retrieve-success", `
		export const protocols = {openai_responses: {
			renderEvents: function() { throw new Error("retrieve success called renderEvents"); },
			renderFinal: function() {
				console.log("renderFinal called");
				return {
					output: [{
						type: "message",
						status: "completed",
						role: "assistant",
						content: [{type: "output_text", text: "retrieved-final", annotations: [], logprobs: []}]
					}]
				};
			}
		}};
	`, logsAppender(&logs))
	c, recorder := newPluginProtocolRetrieveContext("resp_retrieve_success")
	deps := pluginProtocolRetrieveDeps(pinned, &model.Task{
		TaskID:     "task_retrieve_success",
		Platform:   constant.TaskPlatform(pinned.Plugin.Meta.Key),
		UserId:     71,
		Status:     model.TaskStatusSuccess,
		Properties: model.Properties{OriginModelName: "video-model"},
		CreatedAt:  1_710_000_000,
	}, true, nil)

	retrieveTaskPluginResponse(c, deps)

	require.NotEmpty(t, logs)
	assert.Contains(t, logs[0], "renderFinal called")
	assert.Equal(t, http.StatusOK, recorder.Code)
	var response dto.PluginResponsesResponse
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
	assert.Equal(t, "completed", response.Status)
	assert.Equal(t, "resp_retrieve_success", response.ID)
	require.Len(t, response.Output, 1)
	require.Len(t, response.Output[0].Content, 1)
	assert.Equal(t, "retrieved-final", response.Output[0].Content[0].Text)
}

func TestRetrieveTaskPluginResponseStreamOnlySuccessSynthesizesFromEvents(t *testing.T) {
	logs := make([]string, 0, 1)
	pinned := compilePluginProtocolRetrieveEndpoint(t, "retrieve-stream-only", `
		export const protocols = {openai_responses: {
			renderEvents: function() {
				console.log("renderEvents called");
				return {events: [{type: "output", data: "synthesized-retrieve"}], done: true};
			},
			renderFinal: function() { throw new Error("stream-only retrieve called renderFinal"); }
		}};
	`, logsAppender(&logs))
	pinned.Plugin.Meta.Protocols = []pluginruntime.ProtocolClaim{{Name: "openai_responses", Supports: []string{"stream"}}}
	c, recorder := newPluginProtocolRetrieveContext("resp_retrieve_stream")
	deps := pluginProtocolRetrieveDeps(pinned, &model.Task{
		TaskID:     "task_retrieve_stream",
		Platform:   constant.TaskPlatform(pinned.Plugin.Meta.Key),
		UserId:     71,
		Status:     model.TaskStatusSuccess,
		Properties: model.Properties{OriginModelName: "video-model"},
		CreatedAt:  1_710_000_000,
	}, true, nil)

	retrieveTaskPluginResponse(c, deps)

	require.NotEmpty(t, logs)
	assert.Contains(t, logs[0], "renderEvents called")
	assert.Equal(t, http.StatusOK, recorder.Code)
	var response dto.PluginResponsesResponse
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
	assert.Equal(t, "completed", response.Status)
	require.NotEmpty(t, response.Output)
}

func TestRetrieveTaskPluginResponseStreamOnlyPendingAndFailureStayHostEnvelopes(t *testing.T) {
	logs := make([]string, 0, 1)
	pinned := compilePluginProtocolRetrieveEndpoint(t, "retrieve-stream-envelope", `
		export const protocols = {openai_responses: {
			renderEvents: function() { throw new Error("envelope retrieve called renderEvents"); },
			renderFinal: function() { throw new Error("envelope retrieve called renderFinal"); }
		}};
	`, logsAppender(&logs))
	pinned.Plugin.Meta.Protocols = []pluginruntime.ProtocolClaim{{Name: "openai_responses", Supports: []string{"stream"}}}

	t.Run("pending", func(t *testing.T) {
		logs = logs[:0]
		c, recorder := newPluginProtocolRetrieveContext("resp_retrieve_stream_pending")
		deps := pluginProtocolRetrieveDeps(pinned, &model.Task{
			TaskID:     "task_retrieve_stream_pending",
			Platform:   constant.TaskPlatform(pinned.Plugin.Meta.Key),
			UserId:     71,
			Status:     model.TaskStatusInProgress,
			Properties: model.Properties{OriginModelName: "video-model"},
			CreatedAt:  1_710_000_000,
		}, true, nil)
		retrieveTaskPluginResponse(c, deps)
		assert.Empty(t, logs)
		assert.Equal(t, http.StatusOK, recorder.Code)
		var response map[string]any
		require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
		assert.Equal(t, "in_progress", response["status"])
		assert.Empty(t, response["output"])
	})

	t.Run("failure", func(t *testing.T) {
		logs = logs[:0]
		c, recorder := newPluginProtocolRetrieveContext("resp_retrieve_stream_failure")
		deps := pluginProtocolRetrieveDeps(pinned, &model.Task{
			TaskID:     "task_retrieve_stream_failure",
			Platform:   constant.TaskPlatform(pinned.Plugin.Meta.Key),
			UserId:     71,
			Status:     model.TaskStatusFailure,
			Properties: model.Properties{OriginModelName: "video-model"},
		}, true, nil)
		retrieveTaskPluginResponse(c, deps)
		assert.Empty(t, logs)
		assert.Equal(t, http.StatusOK, recorder.Code)
		var response dto.PluginResponsesResponse
		require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
		assert.Equal(t, "failed", response.Status)
		require.NotNil(t, response.Error)
		assert.Equal(t, "The task failed.", response.Error.Message)
	})
}

func TestRetrieveTaskPluginResponseStreamOnlyRenderErrorUsesFailureEnvelope(t *testing.T) {
	pinned := compilePluginProtocolRetrieveEndpoint(t, "retrieve-stream-throw", `
		export const protocols = {openai_responses: {
			renderEvents: function() { throw new Error("retrieve boom"); },
			renderFinal: function() { throw new Error("stream-only retrieve called renderFinal"); }
		}};
	`, pluginruntime.Options{})
	pinned.Plugin.Meta.Protocols = []pluginruntime.ProtocolClaim{{Name: "openai_responses", Supports: []string{"stream"}}}
	c, recorder := newPluginProtocolRetrieveContext("resp_retrieve_stream_throw")
	deps := pluginProtocolRetrieveDeps(pinned, &model.Task{
		TaskID:     "task_retrieve_stream_throw",
		Platform:   constant.TaskPlatform(pinned.Plugin.Meta.Key),
		UserId:     71,
		Status:     model.TaskStatusSuccess,
		Properties: model.Properties{OriginModelName: "video-model"},
		CreatedAt:  1_710_000_000,
	}, true, nil)

	retrieveTaskPluginResponse(c, deps)

	assert.Equal(t, http.StatusOK, recorder.Code)
	assert.NotContains(t, recorder.Body.String(), "retrieve boom")
	var response dto.PluginResponsesResponse
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
	assert.Equal(t, "failed", response.Status)
	require.NotNil(t, response.Error)
	assert.Equal(t, "server_error", response.Error.Code)
	assert.Equal(t, "The task could not be observed.", response.Error.Message)
}

func TestRetrieveTaskPluginResponseFailureUsesFailedEnvelope(t *testing.T) {
	logs := make([]string, 0, 1)
	pinned := compilePluginProtocolRetrieveEndpoint(t, "retrieve-failure", `
		export const protocols = {openai_responses: {
			renderEvents: function() { throw new Error("retrieve failure called renderEvents"); },
			renderFinal: function() {
				console.log("renderFinal called");
				return {};
			}
		}};
	`, logsAppender(&logs))
	c, recorder := newPluginProtocolRetrieveContext("resp_retrieve_failure")
	deps := pluginProtocolRetrieveDeps(pinned, &model.Task{
		TaskID:     "task_retrieve_failure",
		Platform:   constant.TaskPlatform(pinned.Plugin.Meta.Key),
		UserId:     71,
		Status:     model.TaskStatusFailure,
		Properties: model.Properties{OriginModelName: "video-model"},
	}, true, nil)

	retrieveTaskPluginResponse(c, deps)

	assert.Empty(t, logs)
	assert.Equal(t, http.StatusOK, recorder.Code)
	var response dto.PluginResponsesResponse
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
	assert.Equal(t, "failed", response.Status)
	require.NotNil(t, response.Error)
	assert.Equal(t, "server_error", response.Error.Code)
	assert.Equal(t, "The task failed.", response.Error.Message)
}

func TestRetrieveTaskPluginResponseNotFound(t *testing.T) {
	pinned := compilePluginProtocolRetrieveEndpoint(t, "retrieve-404", `
		export const protocols = {openai_responses: {
			renderFinal: function() { return {}; }
		}};
	`, pluginruntime.Options{})
	owned := &model.Task{
		TaskID:     "task_owned",
		Platform:   constant.TaskPlatform(pinned.Plugin.Meta.Key),
		UserId:     71,
		Status:     model.TaskStatusInProgress,
		Properties: model.Properties{OriginModelName: "video-model"},
	}

	tests := []struct {
		name       string
		responseID string
		userID     int
		task       *model.Task
		exists     bool
		plugin     *pluginruntime.LoadedPlugin
		claims     []pluginruntime.ProtocolClaim
	}{
		{name: "bad prefix", responseID: "task_owned", userID: 71, task: owned, exists: true, plugin: pinned.Plugin},
		{name: "missing", responseID: "resp_missing", userID: 71, exists: false, plugin: pinned.Plugin},
		{name: "other user", responseID: "resp_owned", userID: 99, task: owned, exists: false, plugin: pinned.Plugin},
		{name: "no plugin", responseID: "resp_owned", userID: 71, task: owned, exists: true},
		{name: "plugin does not claim protocol", responseID: "resp_owned", userID: 71, task: owned, exists: true, plugin: pinned.Plugin, claims: []pluginruntime.ProtocolClaim{{Name: "openai_video"}}},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			if testCase.plugin != nil {
				if testCase.claims != nil {
					testCase.plugin.Meta.Protocols = testCase.claims
				} else {
					testCase.plugin.Meta.Protocols = []pluginruntime.ProtocolClaim{{Name: "openai_responses", Supports: []string{"stream", "sync", "background"}}}
				}
			}
			c, recorder := newPluginProtocolRetrieveContext(testCase.responseID)
			common.SetContextKey(c, constant.ContextKeyUserId, testCase.userID)
			deps := pluginProtocolRetrieveDeps(pinned, testCase.task, testCase.exists, nil)
			if testCase.plugin == nil {
				deps.resolvePlugin = func(constant.TaskPlatform) (*pluginruntime.LoadedPlugin, *pluginruntime.RoutingGeneration, bool) {
					return nil, nil, false
				}
			}

			retrieveTaskPluginResponse(c, deps)

			assert.Equal(t, http.StatusNotFound, recorder.Code)
			assert.Contains(t, recorder.Body.String(), `"code":"not_found"`)
			assert.Contains(t, recorder.Body.String(), "No response found with id '"+testCase.responseID+"'.")
		})
	}
}

func TestRespondPluginProtocolSubmissionErrorPassesValidationMessage(t *testing.T) {
	pinned := compilePluginProtocolTestEndpoint(t, "protocol-validation-detail", `
		export const protocols = {openai_responses: {
			renderEvents: function() { return {events: [], done: false}; },
			renderFinal: function() { return {}; }
		}};
	`)
	c, recorder := newPluginProtocolTestContext(false, false)
	deps := pluginProtocolTestDeps()
	deps.submit = func(*gin.Context, *relaycommon.RelayInfo) (*taskSubmissionOutcome, *dto.TaskError) {
		return nil, &dto.TaskError{
			Code:       "invalid_request",
			Message:    "model is required",
			StatusCode: http.StatusBadRequest,
			LocalError: true,
		}
	}

	serveTaskPluginProtocol(c, pinned, deps)

	assert.Equal(t, http.StatusBadRequest, recorder.Code)
	assert.Contains(t, recorder.Body.String(), `"message":"model is required"`)
	assert.Contains(t, recorder.Body.String(), `"code":"invalid_request_error"`)
	assert.NotContains(t, recorder.Body.String(), "Invalid task protocol request")
}

func TestRespondPluginProtocolSubmissionErrorKeepsGenericNonValidation400(t *testing.T) {
	pinned := compilePluginProtocolTestEndpoint(t, "protocol-generic-400", `
		export const protocols = {openai_responses: {
			renderEvents: function() { return {events: [], done: false}; },
			renderFinal: function() { return {}; }
		}};
	`)
	c, recorder := newPluginProtocolTestContext(false, false)
	deps := pluginProtocolTestDeps()
	deps.submit = func(*gin.Context, *relaycommon.RelayInfo) (*taskSubmissionOutcome, *dto.TaskError) {
		return nil, &dto.TaskError{
			Code:       "task_not_exist",
			Message:    "task_origin_not_exist",
			StatusCode: http.StatusBadRequest,
			LocalError: true,
		}
	}

	serveTaskPluginProtocol(c, pinned, deps)

	assert.Equal(t, http.StatusBadRequest, recorder.Code)
	assert.Contains(t, recorder.Body.String(), "Invalid task protocol request")
	assert.NotContains(t, recorder.Body.String(), "task_origin_not_exist")
}

func compilePluginProtocolTestEndpoint(t *testing.T, key, source string) pluginruntime.PinnedEndpoint {
	t.Helper()
	return compilePluginProtocolTestEndpointWithOptions(t, key, source, pluginruntime.Options{})
}

func compilePluginProtocolTestEndpointWithOptions(
	t *testing.T,
	key string,
	source string,
	options pluginruntime.Options,
) pluginruntime.PinnedEndpoint {
	t.Helper()
	options.Key = key
	options.Version = "1.0.0"
	options.Concurrency = 1
	engine, err := pluginruntime.Compile(source, options)
	require.NoError(t, err)
	return pluginruntime.PinnedEndpoint{
		Generation: &pluginruntime.RoutingGeneration{Number: 41},
		Plugin: &pluginruntime.LoadedPlugin{
			Meta: pluginruntime.Meta{
				Key:     key,
				Version: "1.0.0",
				Protocols: []pluginruntime.ProtocolClaim{{
					Name:     "openai_responses",
					Supports: []string{"stream", "sync", "background"},
				}},
			},
			Engine: engine,
		},
		Protocol:  "openai_responses",
		Operation: pluginruntime.HostProtocolOperation{Name: "create", Methods: []string{http.MethodPost}, Path: "/v1/responses", BodyKinds: []pluginruntime.BodyKind{pluginruntime.BodyJSON}, ModelField: "model"},
		Model:     "video-model",
	}
}

func newPluginProtocolTestContext(stream, requestBodyStream bool) (*gin.Context, *httptest.ResponseRecorder) {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{}`))
	common.SetContextKey(c, constant.ContextKeyUserId, 71)
	common.SetContextKey(c, constant.ContextKeyTokenId, 81)
	common.SetContextKey(c, constant.ContextKeyUsingGroup, "default")
	c.Set("resolved_task_model", "video-model")
	c.Set(pluginruntime.ContextKeyProtocolRequest, pluginruntime.ProtocolRequestContext{
		RouteRequestContext: pluginruntime.RouteRequestContext{
			Path:   "/v1/responses",
			Method: http.MethodPost,
			Params: map[string]string{},
			Query:  map[string][]string{},
			Body: map[string]any{
				"kind":  "json",
				"value": map[string]any{"model": "video-model", "stream": requestBodyStream},
			},
			RequestBody: map[string]any{
				"model":  "video-model",
				"stream": requestBodyStream,
			},
		},
		Protocol: "openai_responses",
		Stream:   stream,
	})
	return c, recorder
}

func pluginProtocolTestDeps() pluginProtocolBridgeDeps {
	return pluginProtocolBridgeDeps{
		now:                func() time.Time { return time.Unix(1_710_000_000, 0) },
		admissions:         newPluginProtocolObservationLimiter(defaultPluginProtocolObservationLimits),
		protocolLimits:     relay.DefaultPluginProtocolLimits(),
		observationTimeout: time.Hour,
		tickInterval:       time.Nanosecond,
		tickJitter:         0,
		heartbeatInterval:  time.Hour,
		admissionTimeout:   time.Second,
	}
}

func pluginProtocolTestOutcome(
	info *relaycommon.RelayInfo,
	pluginKey string,
	taskID string,
	_ ...any,
) *taskSubmissionOutcome {
	return &taskSubmissionOutcome{
		Result: &relay.TaskSubmitResult{},
		Task: &model.Task{
			TaskID:    taskID,
			Platform:  constant.TaskPlatform(pluginKey),
			UserId:    info.UserId,
			Status:    model.TaskStatusSubmitted,
			CreatedAt: 1_710_000_000,
		},
		RelayInfo: info,
	}
}

func pluginProtocolTestSSEEventTypes(body string) []string {
	lines := strings.Split(body, "\n")
	events := make([]string, 0)
	for _, line := range lines {
		if after, ok := strings.CutPrefix(line, "event: "); ok {
			events = append(events, after)
		}
	}
	return events
}

func setProtocolRequestBackground(c *gin.Context, background bool) {
	request := c.MustGet(pluginruntime.ContextKeyProtocolRequest).(pluginruntime.ProtocolRequestContext)
	if body, ok := request.Body.(map[string]any); ok {
		if value, ok := body["value"].(map[string]any); ok {
			value["background"] = background
		}
	}
}

func compilePluginProtocolRetrieveEndpoint(t *testing.T, key, source string, options pluginruntime.Options) pluginruntime.PinnedEndpoint {
	t.Helper()
	pinned := compilePluginProtocolTestEndpointWithOptions(t, key, source, options)
	pinned.Plugin.Meta.Protocols = []pluginruntime.ProtocolClaim{{Name: "openai_responses", Supports: []string{"stream", "sync", "background"}}}
	return pinned
}

func logsAppender(logs *[]string) pluginruntime.Options {
	if logs == nil {
		return pluginruntime.Options{}
	}
	return pluginruntime.Options{
		Log: func(message string) { *logs = append(*logs, message) },
	}
}

func newPluginProtocolRetrieveContext(responseID string) (*gin.Context, *httptest.ResponseRecorder) {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses/"+responseID, nil)
	c.Params = gin.Params{{Key: "response_id", Value: responseID}}
	common.SetContextKey(c, constant.ContextKeyUserId, 71)
	common.SetContextKey(c, constant.ContextKeyTokenId, 81)
	return c, recorder
}

func pluginProtocolRetrieveDeps(pinned pluginruntime.PinnedEndpoint, task *model.Task, exists bool, err error) pluginProtocolBridgeDeps {
	deps := pluginProtocolTestDeps()
	deps.getByTaskId = func(userId int, taskId string) (*model.Task, bool, error) {
		if !exists {
			return nil, false, err
		}
		if task != nil && (userId != task.UserId || taskId != task.TaskID) {
			return nil, false, err
		}
		return task, task != nil, err
	}
	deps.resolvePlugin = func(constant.TaskPlatform) (*pluginruntime.LoadedPlugin, *pluginruntime.RoutingGeneration, bool) {
		if pinned.Plugin == nil {
			return nil, nil, false
		}
		return pinned.Plugin, pinned.Generation, true
	}
	return deps
}

const imageProtocolTestPlugin = `
export const meta = {apiVersion:1,key:"image-bridge",name:"Image Bridge",version:"1.0.0",author:{name:"Test"},models:["image-model"],fetchMode:"per_task",protocols:["openai_image"]};
export function buildSubmitRequest(ctx){return {url:ctx.baseUrl+"/images"};}
export function parseSubmitResponse(ctx,resp){return {taskId:"vendor"};}
export function buildQueryRequest(){return {url:"https://provider.example"};}
export function parseTaskResult(){return {status:"SUCCESS"};}
export const protocols = {openai_image: {
  decodeRequest: function(ctx) { return {kind:"submit", model: ctx.model, requestBody: ctx.body.value}; },
  render: function(ctx, task) {
    const data = (task.data && task.data.images || []).map(function(url) { return {url: url}; });
    return {data: data, vendor: "test"};
  },
}};
`

func imageProtocolTestEndpoint(t *testing.T) pluginruntime.PinnedEndpoint {
	t.Helper()
	engine, err := pluginruntime.Compile(imageProtocolTestPlugin, pluginruntime.Options{Key: "image-bridge", Version: "1.0.0", Concurrency: 1})
	require.NoError(t, err)
	return pluginruntime.PinnedEndpoint{
		Generation: &pluginruntime.RoutingGeneration{Number: 7},
		Plugin:     &pluginruntime.LoadedPlugin{Meta: pluginruntime.Meta{Key: "image-bridge", Version: "1.0.0", Protocols: []pluginruntime.ProtocolClaim{{Name: pluginruntime.ProtocolOpenAIImage}}}, Engine: engine},
		Protocol:   pluginruntime.ProtocolOpenAIImage,
		Operation:  pluginruntime.HostProtocolOperation{Name: "generate", Methods: []string{http.MethodPost}, Path: "/v1/images/generations", BodyKinds: []pluginruntime.BodyKind{pluginruntime.BodyJSON}, ModelField: "model"},
		Model:      "image-model",
	}
}

func newImageProtocolTestContext(responseFormat string) (*gin.Context, *httptest.ResponseRecorder) {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{}`))
	common.SetContextKey(c, constant.ContextKeyUserId, 71)
	common.SetContextKey(c, constant.ContextKeyTokenId, 81)
	common.SetContextKey(c, constant.ContextKeyUsingGroup, "default")
	c.Set("resolved_task_model", "image-model")
	value := map[string]any{"model": "image-model", "prompt": "a cat", "n": 2}
	if responseFormat != "" {
		value["response_format"] = responseFormat
	}
	c.Set(pluginruntime.ContextKeyProtocolRequest, pluginruntime.ProtocolRequestContext{
		RouteRequestContext: pluginruntime.RouteRequestContext{Path: "/v1/images/generations", Method: http.MethodPost, Params: map[string]string{}, Query: map[string][]string{}, Body: map[string]any{"kind": "json", "value": value}, RequestBody: value},
		Protocol:            pluginruntime.ProtocolOpenAIImage,
		Operation:           "generate",
		Model:               "image-model",
	})
	return c, recorder
}

func imageProtocolTestOutcome(info *relaycommon.RelayInfo, status model.TaskStatus, images ...string) *taskSubmissionOutcome {
	task := &model.Task{TaskID: "task_image", Platform: constant.TaskPlatform("image-bridge"), UserId: info.UserId, ChannelId: 3, Status: status, CreatedAt: 1_710_000_000}
	task.PrivateData.UpstreamTaskID = "vendor"
	if len(images) > 0 {
		task.SetData(map[string]any{"images": images})
	}
	return &taskSubmissionOutcome{Result: &relay.TaskSubmitResult{}, Task: task, RelayInfo: info}
}

// The OpenAI Images protocol answers synchronously: an immediate result is
// rendered by the plugin, `created` is host-filled, and response_format
// b64_json inlines each URL while keeping the URL.
func TestServeTaskPluginImageProtocolRendersImmediateResultAndInlinesBase64(t *testing.T) {
	for _, tc := range []struct {
		name, responseFormat string
		downloadErr          error
		wantB64              []any
	}{
		{"url", "", nil, []any{nil, nil}},
		{"b64_json", "b64_json", nil, []any{"QUFB", "QUFB"}},
		{"b64_json download failure keeps the URL", "b64_json", errors.New("blocked"), []any{nil, nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pinned := imageProtocolTestEndpoint(t)
			c, recorder := newImageProtocolTestContext(tc.responseFormat)
			deps := pluginProtocolTestDeps()
			downloads := 0
			deps.downloadImage = func(url string) (string, string, error) {
				downloads++
				if tc.downloadErr != nil {
					return "", "", tc.downloadErr
				}
				return "image/png", "QUFB", nil
			}
			deps.submit = func(_ *gin.Context, info *relaycommon.RelayInfo) (*taskSubmissionOutcome, *dto.TaskError) {
				return imageProtocolTestOutcome(info, model.TaskStatusSuccess, "https://cdn.example/1.png", "https://cdn.example/2.png"), nil
			}
			serveTaskPluginImageProtocol(c, pinned, deps)
			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			var response map[string]any
			require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
			assert.Equal(t, float64(1_710_000_000), response["created"])
			assert.Equal(t, "test", response["vendor"], "plugin fields are preserved")
			data, ok := response["data"].([]any)
			require.True(t, ok)
			require.Len(t, data, 2)
			for index, entry := range data {
				item := entry.(map[string]any)
				assert.Equal(t, fmt.Sprintf("https://cdn.example/%d.png", index+1), item["url"])
				assert.Equal(t, tc.wantB64[index], item["b64_json"])
			}
			if tc.responseFormat == "b64_json" {
				assert.Equal(t, 2, downloads)
			} else {
				assert.Zero(t, downloads)
			}
		})
	}
}

func TestServeTaskPluginImageProtocolAppliesChannelOverrides(t *testing.T) {
	loaded := make(map[string]*pluginruntime.LoadedPlugin)
	for _, key := range []string{"doubao", "alibaba"} {
		source, err := plugins.Source(key)
		require.NoError(t, err)
		loaded[key], err = pluginruntime.NewRegistry().RegisterFactory(source, pluginruntime.Options{Key: key})
		require.NoError(t, err)
	}
	force := `{"operations":[{"mode":"set","path":"response_format","value":"b64_json","conditions":[{"path":"original_model","mode":"contains","value":"seedream"}]}]}`
	keep := strings.Replace(force, `"mode":"set"`, `"keep_origin":true,"mode":"set"`, 1)
	bailian := strings.Replace(force, `"value":"seedream"`, `"value":"bailian"`, 1)
	for _, tc := range []struct {
		name, clientFormat string
		pluginKey          string
		model              string
		overrides          []string
		prompts            []string
		multipart          bool
		async              bool
		inlineImage        string
		wantParameters     map[string]any
		wantB64            bool
		wantCount          float64
		wantStatus         int
		wantCode           string
		wantNoRetry        bool
	}{
		{name: "original model fills missing format", overrides: []string{force}, wantB64: true},
		{name: "force replaces URL", clientFormat: "url", overrides: []string{force}, wantB64: true},
		{name: "keep origin preserves URL", clientFormat: "url", overrides: []string{keep}},
		{name: "keep origin fills missing format", overrides: []string{keep}, wantB64: true},
		{name: "unmatched condition", overrides: []string{strings.Replace(force, `"value":"seedream"`, `"value":"other"`, 1)}},
		{name: "condition uses mapped model", overrides: []string{strings.Replace(strings.Replace(force, `"original_model"`, `"model"`, 1), `"value":"seedream"`, `"value":"5-0-lite"`, 1)}, wantB64: true},
		{name: "legacy override", overrides: []string{`{"response_format":"b64_json"}`}, wantB64: true},
		{name: "multipart edit preserves upload", multipart: true, overrides: []string{`{"response_format":"b64_json","seed":7}`}, wantB64: true},
		{name: "usage follows overridden group count", overrides: []string{`{"response_format":"b64_json","sequential_image_generation":"auto","sequential_image_generation_options":{"max_images":3}}`}, wantB64: true, wantCount: 3},
		{name: "retry starts from original request", overrides: []string{
			`{"response_format":"b64_json","operations":[{"mode":"append","path":"prompt","value":" first"}]}`,
			`{"operations":[{"mode":"append","path":"prompt","value":" second"}]}`,
		}, prompts: []string{"a cat first", "a cat second"}},
		{name: "retry without rules restores client format", clientFormat: "b64_json", overrides: []string{`{"response_format":"url"}`, `{}`}, wantB64: true},
		{name: "decoder rejects overridden count", overrides: []string{`{"n":129}`}, wantStatus: 400, wantCode: "plugin_request_invalid"},
		{name: "decoder rejects overridden format", overrides: []string{`{"response_format":"invalid"}`}, wantStatus: 400, wantCode: "plugin_request_invalid"},
		{name: "model pin cannot change", overrides: []string{`{"model":"another-model"}`}, wantStatus: 400, wantCode: "channel_param_override_invalid", wantNoRetry: true},
		{name: "invalid rule stops submission", overrides: []string{`{"operations":[{"mode":"invalid","path":"response_format"}]}`}, wantStatus: 400, wantCode: "channel_param_override_invalid", wantNoRetry: true},
		{name: "return error stops submission", overrides: []string{`{"operations":[{"mode":"return_error","value":{"message":"blocked by image rule","status_code":429,"code":"image_rule_blocked"}}]}`}, wantStatus: 429, wantCode: "image_rule_blocked", wantNoRetry: true},
		{name: "alibaba/no overrides preserves URL", pluginKey: "alibaba", overrides: []string{`{}`}},
		{name: "alibaba/client Base64 without overrides", pluginKey: "alibaba", clientFormat: "b64_json", overrides: []string{`{}`}, wantB64: true},
		{name: "alibaba/large inline image", pluginKey: "alibaba", clientFormat: "b64_json", overrides: []string{`{}`}, inlineImage: strings.Repeat("QUFB", (1<<18)+1)},
		{name: "alibaba/Seedream condition does not match", pluginKey: "alibaba", overrides: []string{force}},
		{name: "alibaba/original alias condition", pluginKey: "alibaba", model: "bailian-image", overrides: []string{bailian}, wantB64: true},
		{name: "alibaba/mapped model condition", pluginKey: "alibaba", model: "bailian-image", overrides: []string{strings.Replace(strings.Replace(force, `"original_model"`, `"model"`, 1), `"value":"seedream"`, `"value":"qwen-image"`, 1)}, wantB64: true},
		{name: "alibaba/force replaces URL", pluginKey: "alibaba", clientFormat: "url", overrides: []string{`{"response_format":"b64_json"}`}, wantB64: true},
		{name: "alibaba/keep origin preserves URL", pluginKey: "alibaba", model: "bailian-image", clientFormat: "url", overrides: []string{strings.Replace(bailian, `"mode":"set"`, `"keep_origin":true,"mode":"set"`, 1)}},
		{name: "alibaba/Qwen parameters and usage", pluginKey: "alibaba", overrides: []string{`{"response_format":"b64_json","n":2,"size":"1024x1024"}`}, wantB64: true, wantCount: 2, wantParameters: map[string]any{"n": 2, "size": "1024*1024"}},
		{name: "alibaba/nested provider parameters and usage", pluginKey: "alibaba", overrides: []string{`{"response_format":"b64_json","operations":[{"mode":"set","path":"parameters.n","value":2},{"mode":"set","path":"parameters.size","value":"1024x1024"},{"mode":"set","path":"parameters.watermark","value":false}]}`}, wantB64: true, wantCount: 2, wantParameters: map[string]any{"n": 2, "size": "1024*1024", "watermark": false}},
		{name: "alibaba/multipart Qwen edit", pluginKey: "alibaba", model: "qwen-image-edit-plus", multipart: true, overrides: []string{`{"response_format":"b64_json","n":2,"seed":7,"watermark":false}`}, wantB64: true, wantCount: 2, wantParameters: map[string]any{"n": 2, "seed": 7, "watermark": false}},
		{name: "alibaba/legacy Wan async result", pluginKey: "alibaba", model: "wan2.2-t2i-flash", async: true, overrides: []string{`{"response_format":"b64_json","n":2,"size":"1024x1024"}`}, wantB64: true, wantCount: 2, wantParameters: map[string]any{"n": 2, "size": "1024*1024"}},
		{name: "alibaba/modern Wan async result", pluginKey: "alibaba", model: "wan2.6-t2i", async: true, overrides: []string{`{"response_format":"b64_json","n":2}`}, wantB64: true, wantCount: 2, wantParameters: map[string]any{"n": 2}},
		{name: "alibaba/provider rejects oversized count", pluginKey: "alibaba", overrides: []string{`{"n":129}`}, wantStatus: 400, wantCode: "plugin_request_invalid"},
		{name: "alibaba/provider rejects oversized nested count", pluginKey: "alibaba", overrides: []string{`{"operations":[{"mode":"set","path":"parameters.n","value":129}]}`}, wantStatus: 400, wantCode: "plugin_request_invalid"},
		{name: "alibaba/fixed count model remains restricted", pluginKey: "alibaba", model: "qwen-image-plus", overrides: []string{`{"n":2}`}, wantStatus: 400, wantCode: "plugin_request_invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pluginKey, clientModel := tc.pluginKey, tc.model
			if pluginKey == "" {
				pluginKey = "doubao"
			}
			if clientModel == "" {
				clientModel = "doubao-seedream"
				if pluginKey == "alibaba" {
					clientModel = "qwen-image-3.0-pro"
				}
			}
			upstreamModel := "doubao-seedream-5-0-lite-260128"
			if pluginKey == "alibaba" {
				upstreamModel = clientModel
				if clientModel == "bailian-image" {
					upstreamModel = "qwen-image-3.0-pro"
				}
			}
			plugin := loaded[pluginKey]
			pinned := pluginruntime.PinnedEndpoint{Plugin: plugin, Model: clientModel, Protocol: pluginruntime.ProtocolOpenAIImage}
			c, recorder := newImageProtocolTestContext("")
			c.Set("resolved_task_model", pinned.Model)
			c.Set(pluginruntime.ContextKeyPinnedEndpoint, pinned)
			value := map[string]any{"model": pinned.Model, "prompt": "a cat", "n": 1}
			if tc.clientFormat != "" {
				value["response_format"] = tc.clientFormat
			}
			raw, err := common.Marshal(value)
			require.NoError(t, err)
			request := pluginruntime.ProtocolRequestContext{
				RouteRequestContext: pluginruntime.RouteRequestContext{Body: map[string]any{"kind": "json", "value": value}, BodyText: raw},
				Protocol:            pluginruntime.ProtocolOpenAIImage, Operation: "generate", Model: pinned.Model,
			}
			if tc.multipart {
				var body bytes.Buffer
				writer := multipart.NewWriter(&body)
				fields := map[string][]string{"model": {pinned.Model}, "prompt": {"a cat"}, "n": {"1"}}
				for key, values := range fields {
					require.NoError(t, writer.WriteField(key, values[0]))
				}
				file, err := writer.CreateFormFile("image", "reference.png")
				require.NoError(t, err)
				_, err = file.Write([]byte("AAA"))
				require.NoError(t, err)
				require.NoError(t, writer.Close())
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/edits", &body)
				c.Request.Header.Set("Content-Type", writer.FormDataContentType())
				request.Operation, request.BodyText = "edit", nil
				request.Body = map[string]any{"kind": "multipart", "fields": fields, "files": []any{map[string]any{"ref": "request_file:image", "field": "image", "filename": "reference.png", "mimeType": "image/png", "size": 3}}}
			}
			original, err := common.Marshal(request)
			require.NoError(t, err)
			originalText := string(request.BodyText)
			c.Set(pluginruntime.ContextKeyProtocolRequest, request)
			deps := pluginProtocolTestDeps()
			downloads, built, polls := 0, 0, 0
			var finalAdaptor *taskplugin.TaskAdaptor
			deps.downloadImage = func(string) (string, string, error) {
				downloads++
				return "image/png", "QUFB", nil
			}
			deps.submit = func(c *gin.Context, info *relaycommon.RelayInfo) (*taskSubmissionOutcome, *dto.TaskError) {
				info.PublicTaskID = "task_image"
				for index, rawOverride := range tc.overrides {
					var override map[string]any
					require.NoError(t, common.UnmarshalJsonStr(rawOverride, &override))
					info.ChannelMeta = &relaycommon.ChannelMeta{
						ChannelBaseUrl: "https://provider.example", UpstreamModelName: upstreamModel, ParamOverride: override,
					}
					adaptor := taskplugin.New(plugin)
					adaptor.Init(info)
					if taskErr := adaptor.ValidateRequestAndSetAction(c, info); taskErr != nil {
						assert.Equal(t, tc.wantNoRetry, taskErr.NoRetry)
						return nil, taskErr
					}
					body, err := adaptor.BuildRequestBody(c, info)
					require.NoError(t, err)
					var upstream map[string]any
					require.NoError(t, common.DecodeJson(body, &upstream))
					built++
					assert.NotContains(t, upstream, "response_format", "the host owns Base64 conversion")
					assert.Equal(t, info.UpstreamModelName, upstream["model"])
					wantPrompt := "a cat"
					if len(tc.prompts) > 0 {
						wantPrompt = tc.prompts[index]
					}
					if pluginKey == "alibaba" {
						input := upstream["input"].(map[string]any)
						parameters := upstream["parameters"].(map[string]any)
						assert.NotContains(t, parameters, "response_format")
						assert.EqualValues(t, max(1, tc.wantCount), parameters["n"])
						for key, expected := range tc.wantParameters {
							assert.EqualValues(t, expected, parameters[key], key)
						}
						if tc.model == "wan2.2-t2i-flash" {
							assert.Equal(t, wantPrompt, input["prompt"])
						} else {
							messages := input["messages"].([]any)
							require.Len(t, messages, 1)
							content := messages[0].(map[string]any)["content"].([]any)
							assert.Equal(t, wantPrompt, content[len(content)-1].(map[string]any)["text"])
							if tc.multipart {
								require.Len(t, content, 2)
								assert.Equal(t, "data:image/png;base64,QUFB", content[0].(map[string]any)["image"])
							}
						}
					} else {
						assert.Equal(t, wantPrompt, upstream["prompt"])
						if tc.multipart {
							assert.Equal(t, []any{"data:image/png;base64,QUFB"}, upstream["image"])
							assert.EqualValues(t, 7, upstream["seed"])
						}
					}
					ratios, err := adaptor.EstimateBillingValidated(c, info)
					require.NoError(t, err)
					assert.Equal(t, max(1, tc.wantCount), ratios["image_count"], "usage follows the submitted request")
					finalAdaptor = adaptor
				}
				task := &model.Task{TaskID: "task_image", Platform: constant.TaskPlatform(pluginKey), UserId: info.UserId, Status: model.TaskStatusSuccess,
					Properties: model.Properties{OriginModelName: clientModel, UpstreamModelName: upstreamModel}}
				task.SetData(map[string]any{"data": []any{map[string]any{"url": "https://cdn.example/image.png"}}})
				if pluginKey == "alibaba" {
					result := `{"request_id":"request_image","output":{"choices":[{"message":{"content":[{"image":"https://cdn.example/image.png"}]}}]},"usage":{"output_image_count":1}}`
					if tc.inlineImage != "" {
						result = strings.Replace(result, "https://cdn.example/image.png", "data:image/png;base64,"+tc.inlineImage, 1)
					}
					if tc.async {
						result = `{"output":{"task_id":"upstream_image","task_status":"PENDING"}}`
					}
					parsed, taskErr := finalAdaptor.ParseResponse(c, &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(result))}, info)
					require.Nil(t, taskErr)
					require.NotNil(t, parsed)
					task.PrivateData.UpstreamTaskID, task.Data = parsed.UpstreamTaskID, parsed.TaskData
					if tc.async {
						require.Nil(t, parsed.Immediate)
						assert.Equal(t, "upstream_image", parsed.UpstreamTaskID)
						task.Status = model.TaskStatusSubmitted
					} else {
						require.NotNil(t, parsed.Immediate)
						assert.Equal(t, "SUCCESS", parsed.Immediate.Status)
						assert.EqualValues(t, 1, parsed.Immediate.UsageFacts["image_count"], "completion uses the delivered count rather than the overridden reservation")
						assert.EqualValues(t, 1, finalAdaptor.AdjustBillingOnSubmit(info, parsed.TaskData)["image_count"])
					}
				}
				return &taskSubmissionOutcome{Task: task, RelayInfo: info}, nil
			}
			if tc.async {
				deps.imagePollInterval = time.Nanosecond
				deps.pollTask = func(_ context.Context, task *model.Task) error {
					polls++
					assert.Equal(t, model.TaskStatusSubmitted, string(task.Status))
					completed := []byte(`{"output":{"task_id":"upstream_image","task_status":"SUCCEEDED","results":[{"url":"https://cdn.example/image.png"}]},"usage":{"image_count":1}}`)
					result, err := finalAdaptor.ParseTaskResult(task, &http.Response{StatusCode: http.StatusOK}, completed)
					require.NoError(t, err)
					assert.Equal(t, "SUCCESS", result.Status)
					assert.EqualValues(t, 1, result.UsageFacts["image_count"])
					task.Status, task.Data = model.TaskStatus(result.Status), completed
					return nil
				}
			}
			serveTaskPluginImageProtocol(c, pinned, deps)
			current, err := common.Marshal(request)
			require.NoError(t, err)
			assert.Equal(t, string(original), string(current), "original request maps remain unchanged")
			assert.Equal(t, originalText, string(request.BodyText), "original JSON bytes remain unchanged")
			wantStatus := tc.wantStatus
			if wantStatus == 0 {
				wantStatus = http.StatusOK
			}
			require.Equal(t, wantStatus, recorder.Code, recorder.Body.String())
			if tc.wantCode != "" {
				var response struct {
					Error struct{ Code string } `json:"error"`
				}
				require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
				assert.Equal(t, tc.wantCode, response.Error.Code)
				assert.Zero(t, built)
				assert.Zero(t, downloads)
				return
			}
			assert.Equal(t, len(tc.overrides), built)
			wantPolls := 0
			if tc.async {
				wantPolls = 1
			}
			assert.Equal(t, wantPolls, polls)
			var response struct {
				Data []struct {
					URL string `json:"url"`
					B64 string `json:"b64_json"`
				} `json:"data"`
				Metadata map[string]any `json:"metadata"`
			}
			require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
			require.Len(t, response.Data, 1)
			wantURL, wantB64, wantDownloads := "https://cdn.example/image.png", "", 0
			if tc.inlineImage != "" {
				wantURL, wantB64 = "", tc.inlineImage
			} else if tc.wantB64 {
				wantB64, wantDownloads = "QUFB", 1
			}
			assert.Equal(t, wantDownloads, downloads)
			assert.Equal(t, wantB64, response.Data[0].B64)
			assert.Equal(t, wantURL, response.Data[0].URL)
			if pluginKey == "alibaba" {
				assert.Contains(t, response.Metadata, "output", "vendor metadata remains available with Base64 output")
				usage, ok := response.Metadata["usage"].(map[string]any)
				require.True(t, ok)
				countKey := "output_image_count"
				if tc.async {
					countKey = "image_count"
				}
				assert.EqualValues(t, 1, usage[countKey])
			}
		})
	}
}

func TestImageProtocolOverridesPreservePluginJSONOrder(t *testing.T) {
	source := strings.Replace(imageProtocolTestPlugin, `protocols:["openai_image"]`, `requiredCapabilities:["json-order@1"],protocols:["openai_image"]`, 1)
	source = strings.Replace(source, `return {url:ctx.baseUrl+"/images"}`, `return {url:ctx.baseUrl+"/images",body:ctx.requestBody}`, 1)
	plugin, err := pluginruntime.NewRegistry().Register(source, pluginruntime.Options{})
	require.NoError(t, err)
	c, _ := newImageProtocolTestContext("")
	client := `{"model":"image-model","prompt":"a cat","metadata":{"zeta":1,"alpha":2}}`
	var value map[string]any
	require.NoError(t, common.UnmarshalJsonStr(client, &value))
	c.Set(pluginruntime.ContextKeyProtocolRequest, pluginruntime.ProtocolRequestContext{
		RouteRequestContext: pluginruntime.RouteRequestContext{Body: map[string]any{"kind": "json", "value": value}, BodyText: []byte(client)},
		Protocol:            pluginruntime.ProtocolOpenAIImage, Model: "image-model",
	})
	c.Set(pluginruntime.ContextKeyPinnedEndpoint, pluginruntime.PinnedEndpoint{Plugin: plugin, Protocol: pluginruntime.ProtocolOpenAIImage, Model: "image-model"})
	info := &relaycommon.RelayInfo{
		ChannelMeta:     &relaycommon.ChannelMeta{ChannelBaseUrl: "https://provider.example", UpstreamModelName: "image-model", ParamOverride: map[string]any{"response_format": "b64_json"}},
		OriginModelName: "image-model", TaskRelayInfo: &relaycommon.TaskRelayInfo{},
	}
	adaptor := taskplugin.New(plugin)
	adaptor.Init(info)
	require.Nil(t, adaptor.ValidateRequestAndSetAction(c, info))
	body, err := adaptor.BuildRequestBody(c, info)
	require.NoError(t, err)
	raw, err := io.ReadAll(body)
	require.NoError(t, err)
	assert.Equal(t, `{"model":"image-model","prompt":"a cat","metadata":{"zeta":1,"alpha":2},"response_format":"b64_json"}`, string(raw))
}

// An asynchronous vendor task is polled inside the request until it is
// terminal; a failure and the protocol timeout become OpenAI error envelopes
// while the durable task stays with the background poller.
func TestServeTaskPluginImageProtocolWaitsForAsynchronousTask(t *testing.T) {
	for _, tc := range []struct {
		name        string
		terminal    model.TaskStatus
		wantStatus  int
		wantCode    string
		wantMessage string
	}{
		{"success", model.TaskStatusSuccess, http.StatusOK, "", ""},
		{"failure", model.TaskStatusFailure, http.StatusBadRequest, "image_generation_failed", "DataInspectionFailed"},
		{"timeout", "", http.StatusGatewayTimeout, "task_timeout", "still running"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pinned := imageProtocolTestEndpoint(t)
			c, recorder := newImageProtocolTestContext("")
			common.SetContextKey(c, constant.ContextKeyChannelBaseUrl, "https://private.example.com")
			deps := pluginProtocolTestDeps()
			deps.imagePollInterval = time.Millisecond
			deps.submissionTimeout = 50 * time.Millisecond
			polls := 0
			deps.pollTask = func(_ context.Context, task *model.Task) error {
				polls++
				if polls == 1 {
					return errors.New("transient poll failure")
				}
				if polls < 3 || tc.terminal == "" {
					return nil
				}
				task.Status = tc.terminal
				task.FailReason = "DataInspectionFailed: see https://private.example.com/jobs/1"
				task.SetData(map[string]any{"images": []string{"https://cdn.example/polled.png"}})
				return nil
			}
			deps.submit = func(_ *gin.Context, info *relaycommon.RelayInfo) (*taskSubmissionOutcome, *dto.TaskError) {
				return imageProtocolTestOutcome(info, model.TaskStatusSubmitted), nil
			}
			serveTaskPluginImageProtocol(c, pinned, deps)
			require.Equal(t, tc.wantStatus, recorder.Code, recorder.Body.String())
			var response map[string]any
			require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
			if tc.wantStatus == http.StatusOK {
				assert.GreaterOrEqual(t, polls, 3)
				assert.Equal(t, []any{map[string]any{"url": "https://cdn.example/polled.png"}}, response["data"])
				return
			}
			errorBody := response["error"].(map[string]any)
			assert.Equal(t, tc.wantCode, errorBody["code"])
			assert.Contains(t, errorBody["message"], tc.wantMessage)
			assert.NotContains(t, errorBody["message"], "private.example.com")
		})
	}
}

// Submission failures use the OpenAI error envelope and surface a DashScope
// {code, message} failure body as a readable vendor message.
func TestServeTaskPluginImageProtocolSubmissionErrorUsesOpenAIEnvelope(t *testing.T) {
	pinned := imageProtocolTestEndpoint(t)
	c, recorder := newImageProtocolTestContext("")
	deps := pluginProtocolTestDeps()
	deps.submit = func(*gin.Context, *relaycommon.RelayInfo) (*taskSubmissionOutcome, *dto.TaskError) {
		return nil, service.TaskErrorWrapper(errors.New(`{"code":"InvalidParameter","message":"n must be 1","request_id":"r"}`), "fail_to_fetch_task", http.StatusBadRequest)
	}
	serveTaskPluginImageProtocol(c, pinned, deps)
	require.Equal(t, http.StatusBadRequest, recorder.Code)
	var response map[string]any
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
	errorBody := response["error"].(map[string]any)
	assert.Equal(t, "InvalidParameter", errorBody["code"])
	assert.Equal(t, "invalid_request_error", errorBody["type"])
	assert.Contains(t, errorBody["message"], "n must be 1")
	assert.NotContains(t, errorBody["message"], "request_id")
}

// A synchronous image submission is billable the moment DashScope accepts it.
// A client that disconnects while the upstream call is in flight must not
// cancel that call or refund a durable result: the task row, its settlement
// and its consume log stay, and nothing is written to the closed connection.
func TestServeTaskPluginImageProtocolDisconnectDuringSubmissionKeepsDurableSettlement(t *testing.T) {
	image := "data:image/png;base64," + strings.Repeat("QUFB", (1<<18)+1)
	events := make([]string, 0, 3)
	database := setupTaskSubmissionDatabase(t, true, &events)
	previousLogConsumeEnabled := common.LogConsumeEnabled
	common.LogConsumeEnabled = false
	t.Cleanup(func() { common.LogConsumeEnabled = previousLogConsumeEnabled })

	pinned := imageProtocolTestEndpoint(t)
	c, recorder := newImageProtocolTestContext("")
	c.Set(pluginruntime.ContextKeyPinnedEndpoint, pinned)
	requestContext, cancel := context.WithCancel(c.Request.Context())
	c.Request = c.Request.WithContext(requestContext)
	billing := &taskSubmissionTestBilling{events: &events}
	submitStarted := make(chan struct{})
	releaseSubmit := make(chan struct{})
	done := make(chan struct{})
	polls := 0

	deps := pluginProtocolTestDeps()
	deps.pollTask = func(context.Context, *model.Task) error {
		polls++
		return nil
	}
	deps.submit = func(c *gin.Context, info *relaycommon.RelayInfo) (*taskSubmissionOutcome, *dto.TaskError) {
		info.Billing = billing
		info.TaskRelayInfo.PublicTaskID = "task_image_disconnect"
		info.TaskRelayInfo.LockedChannel = &model.Channel{Id: 1, Type: constant.ChannelTypeTaskPlugin, Name: "image-bridge"}
		info.ChannelMeta = &relaycommon.ChannelMeta{ChannelId: 1, ChannelType: constant.ChannelTypeTaskPlugin}
		return executeTaskSubmissionWith(c, info, func(c *gin.Context, _ *relaycommon.RelayInfo) (*relay.TaskSubmitResult, *dto.TaskError) {
			close(submitStarted)
			<-releaseSubmit
			// The upstream call runs on the request context: a context that
			// followed the client would abort here and refund.
			if requestErr := c.Request.Context().Err(); requestErr != nil {
				return nil, service.TaskErrorWrapperLocal(requestErr, "request_cancelled", http.StatusRequestTimeout)
			}
			return &relay.TaskSubmitResult{
				UpstreamTaskID: "task_image_disconnect",
				Platform:       constant.TaskPlatform(pinned.Plugin.Meta.Key),
				Quota:          7,
				TaskData:       []byte(`{"images":["` + image + `"]}`),
				Immediate:      &relaycommon.TaskInfo{Status: model.TaskStatusSuccess, Progress: "100%", Url: image},
			}, nil
		})
	}

	go func() {
		defer close(done)
		serveTaskPluginImageProtocol(c, pinned, deps)
	}()
	select {
	case <-submitStarted:
	case <-time.After(2 * time.Second):
		require.FailNow(t, "submission did not start")
	}
	cancel()
	close(releaseSubmit)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		require.FailNow(t, "detached submission did not finish")
	}

	assert.Equal(t, []string{"reserve", "insert", "settle"}, events)
	assert.Zero(t, billing.refunds)
	var persisted model.Task
	require.NoError(t, database.Where("task_id = ?", "task_image_disconnect").First(&persisted).Error)
	assert.Equal(t, model.TaskStatus(model.TaskStatusSuccess), persisted.Status)
	assert.Equal(t, 7, persisted.Quota)
	assert.True(t, persisted.PrivateData.ResultDiscarded, "the inline image result is not retained after the barrier")
	assert.Empty(t, persisted.Data)
	assert.Empty(t, persisted.PrivateData.ResultURL)
	assert.Zero(t, polls, "an immediate result is never polled")
	assert.False(t, c.Writer.Written())
	assert.Empty(t, recorder.Body.String())
}

func TestServeTaskPluginImageProtocolRendersAfterProviderSwitch(t *testing.T) {
	for _, pluginKey := range []string{"jingyu", "rh-reverse", "magnific"} {
		t.Run(pluginKey, func(t *testing.T) {
			setupFileRelayTest(t)
			registry := pluginruntime.NewRegistry()
			modelName := "nano-banana-2"
			if pluginKey == "magnific" {
				modelName = "nano-banana-pro"
			}
			firstSource := strings.ReplaceAll(imageProtocolTestPlugin, "image-model", modelName)
			firstSource = strings.ReplaceAll(firstSource, `return {data: data, vendor: "test"};`, `throw new Error("initial provider must not render the fallback result");`)
			_, err := registry.RegisterFactory(firstSource, pluginruntime.Options{Key: "image-bridge"})
			require.NoError(t, err)
			source, err := plugins.Source(pluginKey)
			require.NoError(t, err)
			fallback, err := registry.RegisterFactory(source, pluginruntime.Options{Key: pluginKey})
			require.NoError(t, err)
			generation := registry.Generation()
			candidates := generation.LookupEndpointCandidates(http.MethodPost, "/v1/images/generations", modelName)
			require.Len(t, candidates, 2)
			pinned := pluginruntime.PinnedEndpoint{Generation: generation, Plugin: candidates[0].Plugin, Protocol: candidates[0].Protocol, Operation: candidates[0].Operation, Model: modelName, Candidates: candidates}
			c, recorder := newImageProtocolTestContext("b64_json")
			c.Set("resolved_task_model", pinned.Model)
			c.Set("expected_task_plugin_key", pinned.Plugin.Meta.Key)
			c.Set(pluginruntime.ContextKeyPinnedEndpoint, pinned)
			clientBody := map[string]any{"model": pinned.Model, "prompt": "a cat", "n": 1, "size": "1024x1024", "response_format": "b64_json", "future": map[string]any{"enabled": false, "seed": 0}}
			request := pluginruntime.ProtocolRequestContext{
				RouteRequestContext: pluginruntime.RouteRequestContext{Path: "/v1/images/generations", Method: http.MethodPost, Body: map[string]any{"kind": "json", "value": clientBody}, RequestBody: clientBody},
				Protocol:            pinned.Protocol, Operation: pinned.Operation.Name, Model: pinned.Model,
			}
			c.Set(pluginruntime.ContextKeyProtocolRequest, request)
			events := []string{}
			originalDB := model.DB
			database := setupTaskSubmissionDatabase(t, true, &events)
			require.NoError(t, database.AutoMigrate(&model.Channel{}, &model.Ability{}))
			oldMemory, oldRedis, oldRetry, oldConsume := common.MemoryCacheEnabled, common.RedisEnabled, common.RetryTimes, common.LogConsumeEnabled
			common.MemoryCacheEnabled, common.RedisEnabled, common.RetryTimes, common.LogConsumeEnabled = true, false, 1, false
			t.Cleanup(func() {
				common.MemoryCacheEnabled, common.RedisEnabled, common.RetryTimes, common.LogConsumeEnabled = oldMemory, oldRedis, oldRetry, oldConsume
				model.DB = originalDB
				if originalDB != nil {
					model.InitChannelCache()
				}
			})
			group := pluginKey + "-fallback-test"
			channels := []model.Channel{
				{Id: 8, Type: constant.ChannelTypeTaskPlugin, Key: "test-key", BaseURL: common.GetPointer("https://first.example"), Status: common.ChannelStatusEnabled, Models: pinned.Model, Group: group, Priority: common.GetPointer(int64(10))},
				{Id: 9, Type: constant.ChannelTypeTaskPlugin, Key: "test-key", BaseURL: common.GetPointer("https://jingyuapi.art"), Status: common.ChannelStatusEnabled, Models: pinned.Model, Group: group, Priority: common.GetPointer(int64(0))},
			}
			channels[0].SetSetting(kitdto.ChannelSettings{TaskPluginKey: "image-bridge", FileRelay: &kitdto.ChannelFileRelayPolicy{Enabled: common.GetPointer(true)}})
			channels[1].SetSetting(kitdto.ChannelSettings{TaskPluginKey: pluginKey, FileRelay: &kitdto.ChannelFileRelayPolicy{Enabled: common.GetPointer(false)}})
			require.NoError(t, database.Create(&channels).Error)
			require.NoError(t, database.Create(&model.Ability{Group: group, Model: pinned.Model, ChannelId: 8, Enabled: true}).Error)
			model.InitChannelCache()
			common.SetContextKey(c, constant.ContextKeyUsingGroup, group)
			require.Nil(t, middleware.SetupContextForSelectedChannel(c, &channels[0], pinned.Model))
			deps := pluginProtocolTestDeps()
			attempts := []int{}
			deps.submit = func(c *gin.Context, info *relaycommon.RelayInfo) (*taskSubmissionOutcome, *dto.TaskError) {
				info.TokenGroup, info.UsingGroup = group, group
				info.Billing = &taskSubmissionTestBilling{events: &events}
				return executeTaskSubmissionWith(c, info, func(c *gin.Context, info *relaycommon.RelayInfo) (*relay.TaskSubmitResult, *dto.TaskError) {
					info.InitChannelMeta(c)
					attempts = append(attempts, info.ChannelId)
					if info.ChannelId == 8 {
						// 重试必须从原始客户端请求重新转换。
						c.Set("task_request", map[string]any{"corrupted_provider_field": true})
						return nil, &dto.TaskError{StatusCode: http.StatusServiceUnavailable, LocalError: true, Message: "first provider unavailable"}
					}
					require.Equal(t, 9, info.ChannelId)
					info.UpstreamModelName = pinned.Model
					adaptor := taskplugin.New(fallback)
					adaptor.Init(info)
					require.Nil(t, adaptor.ValidateRequestAndSetAction(c, info))
					facts, err := adaptor.ExtractUsageFactsValidated(c, info)
					require.NoError(t, err)
					assert.InDelta(t, 1, facts["image_count"], 0, "重试采用实际供应商的计费事实")
					value, exists := c.Get("task_request")
					require.True(t, exists)
					encoded, err := common.Marshal(value)
					require.NoError(t, err)
					var converted map[string]any
					require.NoError(t, common.Unmarshal(encoded, &converted))
					if pluginKey == "rh-reverse" {
						converted = converted["payload"].(map[string]any)
						assert.Equal(t, "1k", converted["resolution"])
						assert.Equal(t, "1:1", converted["aspectRatio"])
						assert.NotContains(t, converted, "response_format")
					} else if pluginKey == "magnific" {
						built, buildErr := fallback.Engine.Call(t.Context(), "buildSubmitRequest", map[string]any{"model": pinned.Model, "requestBody": converted, "baseUrl": "https://api.magnific.com", "apiKey": "test-key"})
						require.NoError(t, buildErr)
						encoded, marshalErr := common.Marshal(built)
						require.NoError(t, marshalErr)
						var descriptor map[string]any
						require.NoError(t, common.Unmarshal(encoded, &descriptor))
						assert.Equal(t, "https://api.magnific.com/v1/ai/text-to-image/nano-banana-pro", descriptor["url"])
						converted = descriptor["body"].(map[string]any)
						assert.Equal(t, "1:1", converted["aspect_ratio"])
						assert.NotContains(t, converted, "response_format")
					} else {
						assert.Equal(t, "1024x1024", converted["aspect_ratio"])
						assert.Equal(t, "url", converted["response_format"])
					}
					assert.NotContains(t, converted, "corrupted_provider_field")
					assert.Equal(t, map[string]any{"enabled": false, "seed": float64(0)}, converted["future"])
					payload := map[string]any{"code": "success", "data": map[string]any{"status": "SUCCESS", "results": []any{map[string]any{"url": "https://cdn.example/fallback.png"}}}}
					if pluginKey == "rh-reverse" {
						payload = map[string]any{"id": "vendor-task", "status": "success", "outputUrl": "https://cdn.example/fallback.png"}
					}
					if pluginKey == "magnific" {
						payload = map[string]any{"data": map[string]any{"task_id": "vendor-task", "status": "COMPLETED", "generated": []string{"https://cdn.example/fallback.png"}}}
					}
					body, err := common.Marshal(payload)
					require.NoError(t, err)
					return &relay.TaskSubmitResult{Platform: constant.TaskPlatform(pluginKey), UpstreamTaskID: "vendor-task", TaskData: body, Immediate: &relaycommon.TaskInfo{Status: "SUCCESS", Progress: "100%"}}, nil
				})
			}
			downloads := 0
			deps.downloadImage = func(url string) (string, string, error) {
				downloads++
				assert.Equal(t, "https://cdn.example/fallback.png", url)
				return "image/png", "QUFB", nil
			}
			deps.downloadArtifact = func(_ *gin.Context, task *model.Task, key string) (string, error) {
				downloads++
				assert.Equal(t, constant.TaskPlatform(pluginKey), task.Platform)
				assert.Equal(t, 9, task.ChannelId)
				assert.Equal(t, "image", key)
				return "QUFB", nil
			}
			serveTaskPluginImageProtocol(c, pinned, deps)
			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			var response map[string]any
			require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
			assert.Equal(t, []any{map[string]any{"url": "https://cdn.example/fallback.png", "b64_json": "QUFB"}}, response["data"])
			assert.Equal(t, []int{8, 9}, attempts, "a retry must select the fallback provider")
			assert.Equal(t, 1, downloads, "response_format must still come from the original client request")
		})
	}
}

func TestServeTaskPluginProtocolRendersAfterProviderSwitch(t *testing.T) {
	for _, mode := range []string{"sync", "stream", "background"} {
		t.Run(mode, func(t *testing.T) {
			registry := pluginruntime.NewRegistry()
			const source = `
export const meta = {apiVersion:1,key:"responses-first",name:"Responses failover",version:"1.0.0",author:{name:"Test"},models:["video-model"],fetchMode:"per_task",protocols:[{name:"openai_responses",supports:["sync","stream","background"]}]};
export function buildSubmitRequest(ctx){return {url:ctx.baseUrl+"/submit",body:ctx.requestBody};}
export function parseSubmitResponse(){return {taskId:"upstream-task"};}
export function buildQueryRequest(){return {url:"https://fallback.example/query"};}
export function parseTaskResult(){return {status:"SUCCESS"};}
function render(ctx,task){
  if(meta.key!=="responses-second") throw new Error("initial provider must not render fallback output");
  if(ctx.body.value.input!=="original input" || ctx.upstreamModel!=="fallback-model") throw new Error("incorrect rendering context");
  return task.data.value;
}
export const protocols = {openai_responses:{
  decodeRequest(ctx){return {kind:"submit",model:ctx.model,requestBody:{provider:meta.key,input:ctx.body.value.input,future:ctx.body.value.future}};},
  renderEvents(ctx,task){return {events:[{type:"output",data:render(ctx,task)}],done:true};},
  renderFinal(ctx,task){return {output:[{type:"message",role:"assistant",content:[{type:"output_text",text:render(ctx,task),annotations:[],logprobs:[]}]}]};}
}};`
			_, err := registry.RegisterFactory(source, pluginruntime.Options{})
			require.NoError(t, err)
			_, err = registry.RegisterFactory(strings.ReplaceAll(source, `key:"responses-first"`, `key:"responses-second"`), pluginruntime.Options{})
			require.NoError(t, err)
			generation := registry.Generation()
			candidates := generation.LookupEndpointCandidates(http.MethodPost, "/v1/responses", "video-model")
			require.Len(t, candidates, 2)
			pinned := pluginruntime.PinnedEndpoint{Generation: generation, Plugin: candidates[0].Plugin, Protocol: candidates[0].Protocol, Operation: candidates[0].Operation, Model: "video-model", Candidates: candidates}
			c, recorder := newPluginProtocolTestContext(mode == "stream", mode == "stream")
			c.Set("expected_task_plugin_key", pinned.Plugin.Meta.Key)
			c.Set(pluginruntime.ContextKeyPinnedEndpoint, pinned)
			request := c.MustGet(pluginruntime.ContextKeyProtocolRequest).(pluginruntime.ProtocolRequestContext)
			request.Model, request.Operation = pinned.Model, pinned.Operation.Name
			clientBody := map[string]any{"model": pinned.Model, "input": "original input", "stream": mode == "stream", "background": mode == "background", "future": map[string]any{"enabled": false, "seed": 0}}
			request.Body = map[string]any{"kind": "json", "value": clientBody}
			request.RequestBody = clientBody
			c.Set(pluginruntime.ContextKeyProtocolRequest, request)
			events := []string{}
			originalDB := model.DB
			database := setupTaskSubmissionDatabase(t, true, &events)
			require.NoError(t, database.AutoMigrate(&model.Channel{}, &model.Ability{}, &model.User{}))
			require.NoError(t, database.Create(&model.User{Id: 71, Username: "responses-fallback", Group: "default"}).Error)
			oldMemory, oldRedis, oldRetry, oldConsume := common.MemoryCacheEnabled, common.RedisEnabled, common.RetryTimes, common.LogConsumeEnabled
			common.MemoryCacheEnabled, common.RedisEnabled, common.RetryTimes, common.LogConsumeEnabled = true, false, 1, false
			t.Cleanup(func() {
				common.MemoryCacheEnabled, common.RedisEnabled, common.RetryTimes, common.LogConsumeEnabled = oldMemory, oldRedis, oldRetry, oldConsume
				model.DB = originalDB
				if originalDB != nil {
					model.InitChannelCache()
				}
			})
			const group = "default"
			channels := []model.Channel{
				{Id: 8, Type: constant.ChannelTypeTaskPlugin, Key: "test-key", BaseURL: common.GetPointer("https://first.example"), Status: common.ChannelStatusEnabled, Models: pinned.Model, Group: group, Priority: common.GetPointer(int64(10))},
				{Id: 9, Type: constant.ChannelTypeTaskPlugin, Key: "test-key", BaseURL: common.GetPointer("https://fallback.example"), Status: common.ChannelStatusEnabled, Models: pinned.Model, Group: group, Priority: common.GetPointer(int64(0))},
			}
			channels[0].SetSetting(kitdto.ChannelSettings{TaskPluginKey: "responses-first"})
			channels[1].SetSetting(kitdto.ChannelSettings{TaskPluginKey: "responses-second"})
			require.NoError(t, database.Create(&channels).Error)
			require.NoError(t, database.Create(&model.Ability{Group: group, Model: pinned.Model, ChannelId: 8, Enabled: true}).Error)
			model.InitChannelCache()
			common.SetContextKey(c, constant.ContextKeyUsingGroup, group)
			require.Nil(t, middleware.SetupContextForSelectedChannel(c, &channels[0], pinned.Model))
			deps := pluginProtocolTestDeps()
			attempts := []int{}
			billing := &taskSubmissionTestBilling{events: &events}
			deps.submit = func(c *gin.Context, info *relaycommon.RelayInfo) (*taskSubmissionOutcome, *dto.TaskError) {
				info.TokenGroup, info.UsingGroup, info.Billing = group, group, billing
				return executeTaskSubmissionWith(c, info, func(c *gin.Context, info *relaycommon.RelayInfo) (*relay.TaskSubmitResult, *dto.TaskError) {
					info.InitChannelMeta(c)
					attempts = append(attempts, info.ChannelId)
					selected := c.MustGet(pluginruntime.ContextKeyPinnedEndpoint).(pluginruntime.PinnedEndpoint)
					adaptor := taskplugin.New(selected.Plugin)
					adaptor.Init(info)
					require.Nil(t, adaptor.ValidateRequestAndSetAction(c, info))
					if info.ChannelId == 8 {
						c.Set("task_request", map[string]any{"first_provider_only": true})
						return nil, &dto.TaskError{StatusCode: http.StatusServiceUnavailable, LocalError: true, Message: "first provider unavailable"}
					}
					require.Equal(t, 9, info.ChannelId)
					encoded, err := common.Marshal(c.MustGet("task_request"))
					require.NoError(t, err)
					var converted map[string]any
					require.NoError(t, common.Unmarshal(encoded, &converted))
					assert.Equal(t, "responses-second", converted["provider"])
					assert.Equal(t, "original input", converted["input"])
					assert.Equal(t, map[string]any{"enabled": false, "seed": float64(0)}, converted["future"])
					assert.NotContains(t, converted, "first_provider_only")
					info.UpstreamModelName = "fallback-model"
					return &relay.TaskSubmitResult{Platform: "responses-second", UpstreamTaskID: "fallback-task", TaskData: []byte(`{"value":"fallback output"}`), Immediate: &relaycommon.TaskInfo{Status: "SUCCESS", Progress: "100%"}}, nil
				})
			}
			loads := 0
			deps.loadTask = func(ctx context.Context, userID int, platform constant.TaskPlatform, taskID string) (*model.Task, bool, error) {
				loads++
				assert.Equal(t, constant.TaskPlatform("responses-second"), platform)
				var task model.Task
				err := database.WithContext(ctx).Where("user_id = ? AND platform = ? AND task_id = ?", userID, platform, taskID).First(&task).Error
				return &task, err == nil, err
			}
			events = nil // Exclude fixture inserts from the submission lifecycle.
			serveTaskPluginProtocol(c, pinned, deps)
			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			assert.Equal(t, []int{8, 9}, attempts)
			assert.Equal(t, []string{"reserve", "insert", "settle"}, events)
			assert.Zero(t, billing.refunds)
			var tasks []model.Task
			require.NoError(t, database.Find(&tasks).Error)
			require.Len(t, tasks, 1)
			assert.Equal(t, constant.TaskPlatform("responses-second"), tasks[0].Platform)
			assert.Equal(t, 9, tasks[0].ChannelId)
			if mode == "background" {
				assert.Zero(t, loads)
				assert.True(t, tasks[0].PrivateData.ResponsesBackground)
				var response dto.PluginResponsesResponse
				require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
				assert.Equal(t, tasks[0].TaskID, response.Metadata["task_id"])
				assert.NotContains(t, recorder.Body.String(), "fallback output")
				return
			}
			assert.Equal(t, 1, loads)
			assert.Contains(t, recorder.Body.String(), "fallback output")
			if mode == "stream" {
				assert.Equal(t, "text/event-stream", recorder.Header().Get("Content-Type"))
				assert.Contains(t, pluginProtocolTestSSEEventTypes(recorder.Body.String()), "response.completed")
				assert.NotContains(t, pluginProtocolTestSSEEventTypes(recorder.Body.String()), "response.failed")
			} else {
				var response dto.PluginResponsesResponse
				require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
				assert.Equal(t, "completed", response.Status)
				assert.Equal(t, pinned.Model, response.Model)
			}
		})
	}
}

func TestServeTaskPluginImageProtocolDeliversCredentialedArtifacts(t *testing.T) {
	task := setupGenericTaskTest(t)
	allowPrivateTaskMediaTest(t)
	oldRegistry, oldMemory, oldMaxDownload := pluginruntime.DefaultRegistry, common.MemoryCacheEnabled, constant.MaxFileDownloadMB
	pluginruntime.DefaultRegistry, common.MemoryCacheEnabled, constant.MaxFileDownloadMB = pluginruntime.NewRegistry(), false, 1
	t.Cleanup(func() {
		pluginruntime.DefaultRegistry, common.MemoryCacheEnabled, constant.MaxFileDownloadMB = oldRegistry, oldMemory, oldMaxDownload
	})
	source := strings.Replace(imageProtocolTestPlugin,
		`const data = (task.data && task.data.images || []).map(function(url) { return {url: url}; });`,
		`const data = task.data.entries;`, 1) + `
export function listArtifacts(task) { return task.data.artifacts; }
export function buildContentRequest(ctx) {
  if (ctx.clientRequest.method !== "GET" || ctx.clientRequest.headers) throw new Error("unexpected client headers");
  return {url: ctx.baseUrl + ctx.data.contentPath, headers: {Authorization: "Bearer " + ctx.apiKey}};
}`
	source = strings.ReplaceAll(source, `"image-bridge"`, `"artifact-provider"`)
	plugin, err := pluginruntime.DefaultRegistry.RegisterFactory(source, pluginruntime.Options{Key: "artifact-provider"})
	require.NoError(t, err)
	pinned := imageProtocolTestEndpoint(t)
	pinned.Generation = pluginruntime.DefaultRegistry.Generation()
	selected := pinned
	selected.Plugin = plugin
	imageBytes, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jRZkAAAAASUVORK5CYII=")
	require.NoError(t, err)
	for _, tc := range []struct {
		name, format, publicURL, artifactType, contentPath string
		status, requests                                   int
	}{
		{name: "默认格式交付私有图片", artifactType: "image", contentPath: "/image", status: http.StatusOK, requests: 1},
		{name: "url格式仍交付私有图片", format: "url", artifactType: "image", contentPath: "/image", status: http.StatusOK, requests: 1},
		{name: "b64优先用凭据读取artifact", format: "b64_json", publicURL: "https://cdn.example/public.png", artifactType: "image", contentPath: "/image", status: http.StatusOK, requests: 1},
		{name: "公开地址移除内部key", format: "url", publicURL: "https://cdn.example/public.png", artifactType: "image", contentPath: "/image", status: http.StatusOK},
		{name: "拒绝非图片artifact", artifactType: "video", contentPath: "/image", status: http.StatusBadGateway},
		{name: "拒绝缺失artifact", contentPath: "/image", status: http.StatusBadGateway},
		{name: "公开地址也验证artifact类型", format: "url", publicURL: "https://cdn.example/public.png", artifactType: "video", contentPath: "/image", status: http.StatusBadGateway},
		{name: "上游鉴权失败不重新生成", artifactType: "image", contentPath: "/unauthorized", status: http.StatusBadGateway, requests: 1},
		{name: "拒绝伪装图片内容", artifactType: "image", contentPath: "/not-image", status: http.StatusBadGateway, requests: 1},
		{name: "拒绝声明超大图片", artifactType: "image", contentPath: "/large-length", status: http.StatusBadGateway, requests: 1},
		{name: "拒绝分块超大图片", artifactType: "image", contentPath: "/large-chunked", status: http.StatusBadGateway, requests: 1},
		{name: "同源重定向保留凭据", artifactType: "image", contentPath: "/redirect", status: http.StatusOK, requests: 2},
		{name: "跨源重定向禁止发送凭据", artifactType: "image", contentPath: "/cross-origin", status: http.StatusBadGateway, requests: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests, leakedRequests atomic.Int32
			untrusted := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				leakedRequests.Add(1)
			}))
			defer untrusted.Close()
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				assert.Equal(t, "Bearer artifact-channel-key", r.Header.Get("Authorization"))
				assert.Empty(t, r.Header.Get("Range"))
				assert.Empty(t, r.Header.Get("If-None-Match"))
				if r.URL.Path == "/redirect" {
					http.Redirect(w, r, "/image", http.StatusFound)
					return
				}
				if r.URL.Path == "/cross-origin" {
					http.Redirect(w, r, untrusted.URL+"/image", http.StatusFound)
					return
				}
				if r.URL.Path == "/unauthorized" {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = io.WriteString(w, "artifact-channel-key must never reach the client")
					return
				}
				w.Header().Set("Content-Type", "image/png")
				if r.URL.Path == "/not-image" {
					_, _ = io.WriteString(w, `{"error":"not an image"}`)
					return
				}
				if r.URL.Path == "/large-length" {
					w.Header().Set("Content-Length", strconv.Itoa(2<<20))
					w.WriteHeader(http.StatusOK)
					return
				}
				if r.URL.Path == "/large-chunked" {
					w.(http.Flusher).Flush()
					_, _ = w.Write(imageBytes)
					_, _ = io.WriteString(w, strings.Repeat("x", 1<<20))
					return
				}
				_, _ = w.Write(imageBytes)
			}))
			defer upstream.Close()
			channel := &model.Channel{Id: task.ChannelId, Name: "artifact", Type: constant.ChannelTypeTaskPlugin, Key: "artifact-channel-key", BaseURL: &upstream.URL, Status: common.ChannelStatusEnabled}
			channel.SetSetting(kitdto.ChannelSettings{TaskPluginKey: "artifact-provider"})
			require.NoError(t, model.DB.Save(channel).Error)
			c, recorder := newImageProtocolTestContext(tc.format)
			c.Request.Header.Set("Range", "bytes=0-1")
			c.Request.Header.Set("If-None-Match", "stale")
			deps := pluginProtocolTestDeps()
			submissions := 0
			deps.submit = func(c *gin.Context, info *relaycommon.RelayInfo) (*taskSubmissionOutcome, *dto.TaskError) {
				submissions++
				c.Set(pluginruntime.ContextKeyPinnedEndpoint, selected)
				task.Platform = "artifact-provider"
				task.UserId = info.UserId
				task.PrivateData.Execution = &model.TaskExecutionSnapshot{TaskPlugin: &model.TaskPluginSnapshot{Key: "artifact-provider", Version: "1.0.0"}}
				task.PrivateData.ResultDiscarded = true
				entry := map[string]any{"artifact_key": "image-0", "revised_prompt": "a cat"}
				if tc.publicURL != "" {
					entry["url"], entry["b64_json"] = tc.publicURL, "replace-existing-base64"
				}
				artifacts := []any{}
				if tc.artifactType != "" {
					artifacts = append(artifacts, map[string]any{"key": "image-0", "type": tc.artifactType})
				}
				task.SetData(map[string]any{"entries": []any{entry}, "artifacts": artifacts, "contentPath": tc.contentPath})
				return &taskSubmissionOutcome{Task: task, RelayInfo: info}, nil
			}
			deps.downloadImage = func(string) (string, string, error) {
				t.Error("artifact读取不应退回无凭据的URL下载")
				return "", "", errors.New("unexpected public URL download")
			}
			serveTaskPluginImageProtocol(c, pinned, deps)
			require.Equal(t, tc.status, recorder.Code, recorder.Body.String())
			assert.EqualValues(t, tc.requests, requests.Load())
			assert.Zero(t, leakedRequests.Load())
			assert.Equal(t, 1, submissions)
			assert.Equal(t, model.TaskStatus(model.TaskStatusSuccess), task.Status)
			assert.True(t, task.PrivateData.ResultDiscarded)
			assert.NotContains(t, recorder.Body.String(), "artifact_key")
			assert.NotContains(t, recorder.Body.String(), "artifact-channel-key")
			if tc.status != http.StatusOK {
				assert.Contains(t, recorder.Body.String(), "image_download_failed")
				assert.Contains(t, recorder.Body.String(), "after generation completed")
				return
			}
			var response map[string]any
			require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
			entries, ok := response["data"].([]any)
			require.True(t, ok)
			require.Len(t, entries, 1)
			entry := entries[0].(map[string]any)
			assert.Equal(t, "a cat", entry["revised_prompt"])
			if tc.requests > 0 {
				assert.Equal(t, base64.StdEncoding.EncodeToString(imageBytes), entry["b64_json"])
			}
			if tc.publicURL != "" {
				assert.Equal(t, tc.publicURL, entry["url"])
			} else {
				assert.NotContains(t, entry, "url")
			}
		})
	}
}
