// Source(key) 将此驱动与供应商声明合成为可独立上传的单文件插件。
function createAny2API(config) {
  const canonicalModels = config.canonicalModels || {};
  const imageModels = [...new Set(config.images.concat(Object.keys(config.imageAliases || {})).map((model) => canonicalModels[model] || model))];
  const videoModels = [...new Set(config.videos.concat(Object.keys(config.videoAliases || {})).map((model) => canonicalModels[model] || model))];
  const audioModels = config.audios || [];
  const models3d = config.model3d?.models || {};
  const model3dModels = Object.keys(models3d);
  const responsesModels = model3dModels.concat(audioModels);
  const imagePrice = {
    en: "Image generation unit price",
    zh: "图片生成单价",
    "zh-TW": "圖片生成單價",
    fr: "Prix unitaire de génération d’image",
    ru: "Цена генерации изображения",
    ja: "画像生成単価",
    vi: "Đơn giá tạo ảnh",
  };
  const videoPrice = {
    en: "Video generation unit price",
    zh: "视频生成单价",
    "zh-TW": "影片生成單價",
    fr: "Prix unitaire de génération de vidéo",
    ru: "Цена генерации видео",
    ja: "動画生成単価",
    vi: "Đơn giá tạo video",
  };
  const audioPrice = {
    en: "Audio generation unit price", zh: "音频生成单价", "zh-TW": "音訊生成單價",
    fr: "Prix unitaire de génération audio", ru: "Цена генерации аудио", ja: "音声生成単価", vi: "Đơn giá tạo âm thanh",
  };
  const modelPrice = {
    en: "3D model generation unit price", zh: "3D 模型生成单价", "zh-TW": "3D 模型生成單價",
    fr: "Prix unitaire de génération d’un modèle 3D", ru: "Цена генерации 3D-модели", ja: "3Dモデル生成単価", vi: "Đơn giá tạo mô hình 3D",
  };
  const taskBase = "/" + config.key + "/api/v1/tasks";
  const meta = {
    apiVersion: 1,
    key: config.key,
    name: config.name,
    icon: "text:" + config.icon,
    version: "1.1.0",
    author: { name: "new-api" },
    description: { en: config.name + " image and video task API" + (model3dModels.length ? " with 3D models" : audioModels.length ? " with audio" : ""),
      zh: "通过 Any2API " + config.name + " 后端生成图片、视频" + (model3dModels.length ? "及 3D 模型" : audioModels.length ? "及音频" : "") },
    models: imageModels.concat(videoModels, responsesModels),
    fetchMode: "per_task",
    auth: { type: "api_key" },
    upstreams: ["vendor", "new_api"],
    routes: [
      { method: "POST", path: taskBase, type: "submit", decode: "createTask", render: "taskView" },
      { method: "POST", path: taskBase + "/json", type: "submit", decode: "createJSONTask", render: "taskView" },
      { method: "GET", path: taskBase + "/:task_id", type: "query", render: "taskView" },
      { method: "GET", path: taskBase + "/:task_id/content", type: "content" },
      { method: "HEAD", path: taskBase + "/:task_id/content", type: "content" },
    ],
    protocols: [
      { name: "openai_image", models: imageModels },
      { name: "openai_video", models: videoModels },
      ...(responsesModels.length ? [{ name: "openai_responses", models: responsesModels, supports: ["sync", "background"] }] : []),
    ],
    usageSchema: { image_count: { type: "number", unit: "count", description: imagePrice } },
    // 视频按成品数量计费；cost.power/credits 不是可核验的最终消耗。
    usageProfiles: [
      { models: videoModels, schema: { video_count: { type: "number", unit: "count", description: videoPrice } } },
      ...(audioModels.length ? [{ models: audioModels, schema: { audio_count: { type: "number", unit: "count", description: audioPrice } } }] : []),
      ...(model3dModels.length ? [{ models: model3dModels, schema: { model_count: { type: "number", unit: "count", description: modelPrice } } }] : []),
    ],
  };

  function object(value) {
    return value !== null && typeof value === "object" && !Array.isArray(value);
  }
  function text(value) {
    return typeof value === "string" ? value.trim() : "";
  }
  function remote(value) {
    return /^https?:\/\/[^\s]+$/i.test(text(value));
  }
  function local(value) {
    return /^\/files\/outputs\/[^?#]+$/.test(text(value)) && !value.includes("..");
  }
  function unwrap(body) {
    if (!object(body) || body.ok !== true || !object(body.data)) throw new Error("上游未返回有效任务 envelope");
    return body.data;
  }
  function modality(ctx) {
    if (ctx.action?.startsWith("generate_")) return ctx.action.slice("generate_".length);
    const model = ctx.upstreamModel || ctx.model;
    if (model3dModels.includes(model)) return "model";
    if (audioModels.includes(model)) return "audio";
    return videoModels.includes(model) ? "video" : "image";
  }
  function modelName(ctx) {
    const model = ctx.upstreamModel || ctx.model;
    return (config.imageAliases || {})[model] || (config.videoAliases || {})[model] || model;
  }
  function endpoint(ctx, path) {
    return ctx.baseUrl.replace(/\/+$/, "") + (ctx.upstream && ctx.upstream.kind === "new_api" ? "/" + config.key : "") + path;
  }
  function headers(ctx) {
    return ctx.upstream && ctx.upstream.kind === "new_api" ? { Authorization: "Bearer " + ctx.apiKey } : { "X-API-Key": ctx.apiKey };
  }
  function quantity(value, key, maximum) {
    if (!Number.isInteger(value) || value < 1 || value > maximum) throw new Error(key + " 必须是 1 到 " + maximum + " 之间的整数");
    return value;
  }
  function validate(req, selected) {
    if (!object(req.extra)) throw new Error("extra 必须是 JSON 对象");
    for (const values of [req, req.extra]) {
      for (const key of ["count", "generate_count", "n", "numberOfGenerations", "numberOfImages", "numberOfVideos", "batch_size", "task_count"]) {
        if (values[key] !== undefined && values[key] !== null) quantity(values[key], key, 128);
      }
      for (const key of ["duration", "seconds"]) {
        if (key === "duration" && selected === config.autoDurationModel && values[key] === -1) continue;
        if (values[key] !== undefined && values[key] !== null && (!Number.isInteger(values[key]) || values[key] < 1 || values[key] > 3600))
          throw new Error(key + " 必须是 1 到 3600 之间的整数");
      }
      for (const key of ["draft_task_id", "source_task_id", "draftTaskId"]) {
        if (values[key] !== undefined) throw new Error("暂不支持样片转正片任务");
      }
      if (values.draft !== undefined && values.draft !== false) throw new Error("暂不支持样片生成");
    }
    if (req["async"] !== undefined && typeof req["async"] !== "boolean") throw new Error("async 必须是布尔值");
    if (req.stream !== undefined && req.stream !== false) throw new Error("此接口不支持流式生成");
    if (req.mask !== undefined) throw new Error("此供应商任务接口不支持 mask");
    if (text(req.resolution).toLowerCase() === "draft") throw new Error("暂不支持样片生成");
  }
  function requestBody(ctx) {
    const body = ctx.body || {};
    const uploads = [];
    let req;
    if (body.kind === "json") {
      if (!object(body.value)) throw new Error("请求体必须是 JSON 对象");
      req = utils.json.clone(body.value);
    } else if (body.kind === "multipart") {
      req = {};
      for (const key of Object.keys(body.fields || {})) {
        const values = body.fields[key];
        if (values.length !== 1) throw new Error(key + " 只能提供一次");
        const value = values[0];
        if (["count", "generate_count", "n", "duration", "seconds", "seed"].includes(key)) req[key] = Number(value);
        else if (["extra", "extra_json", "metadata", "async", "stream", "draft"].includes(key)) req[key] = JSON.parse(value);
        else req[key] = value;
      }
      for (const file of body.files || []) {
        const frame = config.frameUploads && ["start_frame", "end_frame"].includes(file.field);
        if (!frame && !["references", "image", "image[]", "input_reference"].includes(file.field)) throw new Error("不支持文件字段 " + file.field);
        uploads.push({ ref: file.ref, filename: file.filename, ...(frame ? { role: file.field } : {}) });
      }
    } else throw new Error("需要 JSON 或 multipart 请求体");
    return { req: req, uploads: uploads, multipart: body.kind === "multipart" };
  }
  function decode(ctx, media, jsonOnly) {
    if (jsonOnly && ctx.body.kind !== "json") throw new Error("此入口需要 JSON 请求体");
    const input = requestBody(ctx),
      req = input.req;
    const nativeModel =
      config.workflow && text(req.model) && req.model !== "configured-in-space" ? text(req.model) : text(req.capability_id) || text(req.model);
    const defaultModel = config.model3d && nativeModel === config.model3d.capabilityId ? config.model3d.defaultModel : nativeModel;
    const clientModel = text(ctx.model) || canonicalModels[defaultModel] || defaultModel;
    if (!clientModel) throw new Error("必须提供 model 或 capability_id");
    if (!media) {
      if (!meta.models.includes(clientModel)) throw new Error("模型未在插件中声明");
      media = modality({ model: clientModel });
    }
    if (req.extra === undefined) req.extra = req.extra_json === undefined ? {} : req.extra_json;
    delete req.extra_json;
    if (!object(req.extra)) throw new Error("extra 必须是 JSON 对象");
    if ((media === "image" || media === "video") && ctx.model) {
      const target = config.countField;
      if (req.n !== undefined) {
        if (media === "image" && config.extraImageCounts) {
          if (req.extra.image_count !== undefined && req.extra.image_count !== req.n) throw new Error("n 与 image_count 必须一致");
          req.extra.image_count = req.n;
        } else if (!target && !config.workflow && req.n !== 1) throw new Error("此供应商不支持请求生成数量");
        if (config.workflow) {
          const key = media === "video" ? "numberOfVideos" : "numberOfImages";
          if (req.extra[key] !== undefined && req.extra[key] !== req.n) throw new Error("n 与 " + key + " 必须一致");
          req.extra[key] = req.n;
        }
        if (target) {
          if (req[target] !== undefined && req[target] !== req.n) throw new Error("n 与 " + target + " 必须一致");
          req[target] = req.n;
        }
      }
      if (req.seconds !== undefined) {
        const seconds = typeof req.seconds === "string" && /^\d+$/.test(req.seconds) ? Number(req.seconds) : req.seconds;
        if (req.duration !== undefined && req.duration !== seconds) throw new Error("seconds 与 duration 必须一致");
        req.duration = seconds;
      }
      if (req.aspect_ratio !== undefined) {
        if (req.ratio !== undefined && req.ratio !== req.aspect_ratio) throw new Error("ratio 与 aspect_ratio 必须一致");
        req.ratio = req.aspect_ratio;
      }
      if (req.size !== undefined && req.size !== "auto") {
        const match = /^(\d+)x(\d+)$/.exec(text(req.size));
        if (!match) throw new Error("size 必须是 WIDTHxHEIGHT 或 auto");
        const width = Number(match[1]),
          height = Number(match[2]);
        if (!Number.isSafeInteger(width) || !Number.isSafeInteger(height) || width < 1 || height < 1) throw new Error("size 必须包含正整数宽高");
        let a = width,
          b = height;
        while (b) {
          const remainder = a % b;
          a = b;
          b = remainder;
        }
        const ratio = width / a + ":" + height / a;
        const resolution =
          media === "image"
            ? { 1024: "1K", 1536: "1.5K", 2048: "2K", 3072: "3K", 4096: "4K" }[Math.max(width, height)]
            : { 480: "480p", 720: "720p", 1080: "1080p", 2160: "4k" }[Math.min(width, height)];
        if (!resolution) throw new Error("此 size 无法转换，请使用 resolution 和 ratio");
        if (req.ratio !== undefined && req.ratio !== ratio) throw new Error("size 与 ratio 必须一致");
        if (req.resolution !== undefined && req.resolution !== resolution) throw new Error("size 与 resolution 必须一致");
        req.ratio = ratio;
        req.resolution = resolution;
      }
      // Any2API 的 A 系任务端点只通过 references 文件接收素材，没有 URL 下载字段。
      for (const key of ["image", "image[]", "images", "image_url", "image_urls", "input_reference"]) {
        if (req[key] !== undefined) throw new Error("参考素材请通过 multipart 文件上传，当前供应商任务接口不支持 URL 素材");
      }
      for (const key of ["n", "seconds", "aspect_ratio", "size", "stream", "response_format"]) delete req[key];
      delete req.capability_id;
      delete req.model;
    }
    if (ctx.operation === "edit" && !input.uploads.length) throw new Error("图片编辑必须提供 multipart 参考文件");
    if (
      input.multipart &&
      !config.extraField &&
      (Object.keys(req.extra).length ||
        Object.keys(req).some(function (key) {
          return !config.fields.includes(key) && key !== "extra";
        }))
    )
      throw new Error("当前供应商 multipart 不支持 extra；请使用 JSON 或移除扩展参数");
    validate(req, ctx.upstreamModel || clientModel);
    return {
      kind: "submit",
      model: clientModel,
      action: "generate_" + media,
      requestBody: { payload: req, uploads: input.uploads, multipart: input.multipart },
    };
  }
  function payload(ctx) {
    const req = utils.json.clone(ctx.requestBody.payload);
    const selected = modelName(ctx);
    const media = modality(ctx);
    const models = { image: config.images, video: config.videos, audio: audioModels, model: model3dModels }[media];
    if (!models?.includes(selected)) throw new Error("上游模型未声明，请配置渠道模型映射");
    req.capability_id = media === "model" ? config.model3d.capabilityId : config.workflow ? "magnific-workflow-" + media : selected;
    req.model = config.workflow && selected.startsWith("magnific-workflow-") ? "configured-in-space" : selected;
    if (req["async"] === undefined) req["async"] = true;
    if (media === "image" || media === "video") {
      const defaults = (config.defaults || {})[selected] || {};
      for (const key of Object.keys(defaults)) if (req[key] === undefined) req[key] = defaults[key];
      if (!config.catalogDefaults) {
        if (req.ratio === undefined) req.ratio = config.singleVideoModels?.includes(selected) ? "1:1" : media === "video" ? "16:9" : "1:1";
        if (req.resolution === undefined && !req.quality) req.resolution = media === "video" ? "720p" : config.imageResolution || "1K";
      }
      if (config.countField && req[config.countField] === undefined)
        req[config.countField] = config.defaultCounts && config.defaultCounts[selected] !== undefined ? config.defaultCounts[selected] : 1;
    }
    // 未知字段放进供应商的扩展参数，保留嵌套对象与显式零值。
    for (const key of Object.keys(req)) {
      if (config.fields.includes(key) || key === "extra") continue;
      if (req.extra[key] !== undefined) throw new Error("扩展参数重复: " + key);
      req.extra[key] = req[key];
      delete req[key];
    }
    validate(req, selected);
    if (config.extraImageCounts && req.extra.image_count !== undefined &&
        (!config.images.includes(selected) || !config.extraImageCounts.includes(req.extra.image_count))) throw new Error("image_count 仅支持图片模型和数量 1、2、4");
    if (config.countField) quantity(req[config.countField], config.countField, config.maxCount || 128);
    if (media === "model") validateModel3d(req, models3d[selected], ctx.requestBody.uploads);
    if (config.workflow && (media === "image" || media === "video")) {
      const countKey = media === "video" ? "numberOfVideos" : "numberOfImages";
      const legacy = req.extra.numberOfGenerations;
      if (legacy !== undefined) {
        if (req.extra[countKey] !== undefined && req.extra[countKey] !== legacy) throw new Error("生成数量字段必须一致");
        req.extra[countKey] = legacy;
        delete req.extra.numberOfGenerations;
      }
      if (req.extra[media === "video" ? "numberOfImages" : "numberOfVideos"] !== undefined) throw new Error("生成数量字段与任务类型不匹配");
      if (req.model === "configured-in-space" || config.singleVideoModels?.includes(selected)) {
        if (req.extra[countKey] !== undefined) quantity(req.extra[countKey], countKey, 1);
        delete req.extra[countKey];
      } else if (req.extra[countKey] !== undefined) quantity(req.extra[countKey], countKey, config.workflowCountLimit || 128);
    }
    return req;
  }
  function validateModel3d(req, contract, uploads) {
    const mode = req.extra.input_mode === undefined ? "image" : req.extra.input_mode;
    if (mode === "text") {
      if (!contract.textPromptLimit) throw new Error(req.model + " 不支持文生 3D");
      if (!text(req.prompt) || req.prompt.trim().length > contract.textPromptLimit) throw new Error("prompt 必须为 1 到 " + contract.textPromptLimit + " 个字符");
      if (uploads.length) throw new Error("文生 3D 不接受参考图");
    } else if (mode === "image") {
      quantity(uploads.length, "参考图数量", contract.maxReferences);
      if (uploads.some((file) => file.role || !/\.(jpe?g|png|webp)$/i.test(file.filename))) throw new Error("3D 只接受 JPEG、PNG 或 WebP 参考图");
      if (req.prompt === undefined) req.prompt = "";
    } else throw new Error("input_mode 必须为 image 或 text");
    const views = req.extra.image_views;
    if (views != null && (!Array.isArray(views) || views.length !== uploads.length || new Set(views).size !== views.length ||
      views.some((view) => !["front", "left", "back", "right"].includes(view)) ||
      (contract.multiviewRequiresFront && uploads.length > 1 && !views.includes("front"))))
      throw new Error("image_views 必须按上传顺序提供符合模型要求的不重复视角");
  }
  function buildSubmitRequest(ctx) {
    const req = payload(ctx);
    const uploads = ctx.requestBody.uploads || [];
    const multipart = uploads.length > 0 || ctx.requestBody.multipart;
    if (!multipart) return { url: endpoint(ctx, "/api/v1/tasks/json"), method: "POST", headers: headers(ctx), body: req };
    const extraField = config.extraField;
    if (!extraField && Object.keys(req.extra).length) throw new Error("当前供应商 multipart 不支持 extra；请使用 JSON 或移除扩展参数");
    const parts = [];
    for (const key of Object.keys(req)) {
      if (key === "extra") {
        if (extraField) parts.push({ name: extraField, value: JSON.stringify(req.extra) });
        continue;
      }
      if (req[key] === undefined || req[key] === null) continue;
      parts.push({ name: key, value: typeof req[key] === "object" ? JSON.stringify(req[key]) : String(req[key]) });
    }
    for (const file of uploads) parts.push({ name: file.role || "references", fileRef: file.ref, filename: file.filename });
    return { url: endpoint(ctx, "/api/v1/tasks"), method: "POST", headers: headers(ctx), bodyType: "multipart", parts: parts };
  }
  function outputs(body) {
    const data = unwrap(body),
      result = [];
    const images = Array.isArray(data.images) ? data.images : [];
    for (let index = 0; index < images.length; index++) {
      const item = images[index];
      if (!object(item)) continue;
      const media = text(item.media_type).split("/")[0];
      const type = media === "model" ? "file" : media === "video" || media === "audio" ? media : "image";
      const key = type + "_" + index;
      const gateway = item.artifact_key === key;
      if (!gateway && !remote(item.url) && !local(item.local_path) && !local(item.url)) continue;
      const mimeType = type === "file" && text(item.format).toLowerCase() === "glb" ? "model/gltf-binary" :
        type === "audio" && text(item.format).toLowerCase() === "mp3" ? "audio/mpeg" : "";
      result.push({ key, type, item, index, gateway, mimeType });
    }
    return result;
  }
  function parseTaskResult(ctx, body) {
    const data = unwrap(body);
    let status =
      {
        created: "QUEUED",
        validating: "IN_PROGRESS",
        uploading: "IN_PROGRESS",
        preparing: "IN_PROGRESS",
        submitted: "IN_PROGRESS",
        polling: "IN_PROGRESS",
        downloading: "IN_PROGRESS",
        success: "SUCCESS",
        failed: "FAILURE",
        timeout: "FAILURE",
        cancelled: "FAILURE",
      }[data.status] || "UNKNOWN";
    let reason = text(data.error);
    const media = modality(ctx);
    const type = media === "model" ? "file" : media;
    const items = outputs(body).filter((item) => item.type === type);
    if (status === "SUCCESS" && !items.length) {
      status = "FAILURE";
      reason = "上游未返回可读取的成品";
    }
    return {
      taskId: ctx.taskId || data.id,
      status: status,
      progress: status === "SUCCESS" ? "100%" : "0%",
      reason: reason,
      url: items.length && !items[0].gateway && remote(items[0].item.url) ? items[0].item.url : "",
    };
  }
  function parseSubmitResponse(ctx, response) {
    const data = unwrap(response.body);
    if (!text(data.id)) throw new Error("上游响应缺少任务 id");
    const result = parseTaskResult(ctx, response.body);
    return { taskId: data.id, taskData: response.body, immediate: ["SUCCESS", "FAILURE"].includes(result.status) ? result : undefined };
  }
  function extractUsage(ctx) {
    const req = payload(ctx);
    let count = config.countField ? req[config.countField] : 1;
    if (config.extraImageCounts && req.extra.image_count !== undefined) count = req.extra.image_count;
    const media = modality(ctx);
    if (config.workflow && (media === "image" || media === "video"))
      count = req.extra[media === "video" ? "numberOfVideos" : "numberOfImages"] ?? count;
    return { [media + "_count"]: count };
  }
  function extractUsageOnComplete(ctx, result, body) {
    if (result.status !== "SUCCESS") return {};
    const media = modality(ctx);
    const type = media === "model" ? "file" : media;
    const count = outputs(body).filter((item) => item.type === type).length;
    if (count < 1 || count > 128) return {};
    // 主模型和低模预览是同一次生成。
    return { [media + "_count"]: media === "model" ? 1 : count };
  }
  function listArtifacts(task) {
    if (task.status !== "SUCCESS") return [];
    return outputs(task.data).map(function (output) {
      return { key: output.key, type: output.type, ...(output.mimeType ? { mimeType: output.mimeType } : {}) };
    });
  }
  function buildContentRequest(ctx) {
    const output = outputs(ctx.data).find(function (item) {
      return item.key === ctx.artifactKey;
    });
    if (!output) throw new Error("artifact_not_found");
    if (!output.gateway && !local(output.item.local_path) && remote(output.item.url))
      return { url: output.item.url, method: ctx.clientRequest.method, credentialless: true };
    if (ctx.upstream && ctx.upstream.kind === "new_api")
      return {
        url:
          ctx.baseUrl.replace(/\/+$/, "") +
          "/v1/tasks/" +
          encodeURIComponent(ctx.upstreamTaskId) +
          "/artifacts/" +
          encodeURIComponent(ctx.artifactKey) +
          "/content",
        method: ctx.clientRequest.method,
        headers: headers(ctx),
      };
    return {
      url: endpoint(ctx, local(output.item.local_path) ? output.item.local_path : output.item.url),
      // Any2API 的文件下载路由只注册 GET，宿主仍按客户端 HEAD 返回响应头。
      method: output.type === "file" || output.type === "audio" ? "GET" : ctx.clientRequest.method,
      headers: headers(ctx),
    };
  }
  function taskView(ctx, task) {
    const body = utils.json.clone(task.data || { ok: true, data: {} });
    const data = unwrap(body);
    data.id = task.task_id;
    const status = { NOT_START: "created", SUBMITTED: "submitted", QUEUED: "created", IN_PROGRESS: "polling", SUCCESS: "success", FAILURE: "failed" }[
      task.status
    ];
    if (task.status === "FAILURE" && !["failed", "timeout", "cancelled"].includes(data.status)) data.status = status;
    else if (!["SUCCESS", "FAILURE"].includes(task.status) && !data.status) data.status = status || "created";
    if (task.fail_reason) data.error = task.fail_reason;
    data.raw = {};
    data.events = [];
    data.remote_thread_id = null;
    data.remote_run_id = null;
    if (object(data.params)) delete data.params.pending_references;
    if (task.status === "SUCCESS" && (model3dModels.length || audioModels.length)) {
      for (const output of outputs(body)) {
        if (!output.gateway && !local(output.item.local_path) && remote(output.item.url)) continue;
        const path = "/v1/tasks/" + encodeURIComponent(task.task_id) + "/artifacts/" + output.key + "/content";
        output.item.url = ctx.artifacts?.[output.key]?.url || path;
        output.item.local_path = null;
        output.item.artifact_key = output.key;
      }
    }
    return body;
  }
  return {
    meta: meta,
    buildSubmitRequest: buildSubmitRequest,
    parseSubmitResponse: parseSubmitResponse,
    buildQueryRequest: function (ctx) {
      return { url: endpoint(ctx, "/api/v1/tasks/" + encodeURIComponent(ctx.taskId)), method: "GET", headers: headers(ctx) };
    },
    parseTaskResult: parseTaskResult,
    extractUsage: extractUsage,
    extractUsageOnComplete: extractUsageOnComplete,
    listArtifacts: listArtifacts,
    buildContentRequest: buildContentRequest,
    native: {
      createTask: function (ctx) {
        return decode(ctx, "", false);
      },
      createJSONTask: function (ctx) {
        return decode(ctx, "", true);
      },
      taskView: taskView,
    },
    protocols: {
      openai_image: {
        decodeRequest: function (ctx) {
          return decode(ctx, "image", false);
        },
        render: function (ctx, task) {
          return {
            data: outputs(task.data)
              .filter(function (item) {
                return item.type === "image";
              })
              .map(function (output) {
                const item = { artifact_key: output.key };
                if (!output.gateway && remote(output.item.url)) item.url = output.item.url;
                return item;
              }),
          };
        },
      },
      openai_video: {
        decodeRequest: function (ctx) {
          return decode(ctx, "video", false);
        },
        render: function (ctx, task) {
          const output = outputs(task.data).find(function (item) {
            return item.type === "video";
          });
          return output && !output.gateway && remote(output.item.url) ? { url: output.item.url } : {};
        },
      },
      ...(responsesModels.length ? { openai_responses: {
        decodeRequest: function (ctx) {
          const media = modality({ model: ctx.upstreamModel || ctx.model });
          const { model, input, prompt, stream, ...extra } = ctx.body.value;
          const value = prompt ?? input;
          if (typeof value !== "string") throw new Error("input 必须是文本字符串，上传参考素材请使用原生 multipart 入口");
          if (prompt !== undefined && input !== undefined && prompt !== input) throw new Error("input 与 prompt 必须一致");
          if (extra.extra === undefined && extra.extra_json === undefined) extra.extra = {};
          if (media === "model" && object(extra.extra) && extra.extra.input_mode === undefined && extra.input_mode === undefined)
            extra.extra = { ...extra.extra, input_mode: "text" };
          return decode({ ...ctx, body: { kind: "json", value: { ...extra, prompt: value } } }, media, true);
        },
        renderFinal: function (ctx, task) {
          const content = outputs(task.data).filter((output) => output.type === "file" || output.type === "audio").map((output) => {
            const artifact = ctx.artifacts?.[output.key];
            if (!artifact?.url) throw new Error("artifact_not_found");
            return { type: "output_text", text: artifact.url, annotations: [], logprobs: [] };
          });
          return { output: [{ type: "message", role: "assistant", content }] };
        },
      } } : {}),
    },
  };
}
