// 模型与默认值来自 Any2API LibTV capability registry。
const MAGI_MODEL = "magi-2";
const FLASH_MODEL = "star-video2.5-flash";
const DRAFT_MODEL = "star-video2.5-draft";

const plugin = createAny2API({
  key: "libtv",
  name: "LibTV",
  icon: "Li",
  extraField: "extra",
  countField: "count",
  maxCount: 4,
  fields: ["capability_id", "prompt", "model", "resolution", "quality", "ratio", "count", "duration", "async"],
  images: [
    "seedream-4",
    "seedream-4.5",
    "jimeng-4.6",
    "doubao-seedream-5-0-pro",
    "doubao-seedream-5-5",
    "nebula-2-flash",
    "nebula-ultra",
    "lib-image-2",
    "lib-image-2.5-s",
    "lib-image-2.5-f",
    "lib-image-2.6-a",
    "lib-image-2.6-s",
    "qwen-image-3",
    "mj-v8.2",
    "mj-v8.1",
    "mj-v7",
    "mj-niji7",
  ],
  videos: [
    MAGI_MODEL,
    "star-video2.5",
    FLASH_MODEL,
    DRAFT_MODEL,
    "star-video2",
    "star-video2-fast",
    "star-video2-mini",
    "MiniMax-Hailuo-H3",
    "wanx3.0",
    "happy-horse-1.1",
    "happy-horse-1",
    "kling-v4",
    "kling-v3-omni",
    "kling-v3-turbo",
    "kling-video-o3",
  ],
  imageAliases: {
    "gpt-image-2": "lib-image-2",
    "gpt-image-2.5-flare": "lib-image-2.5-f",
    "gpt-image-2.5-sunburst": "lib-image-2.5-s",
    "nano-banana-2": "nebula-2-flash",
    "nano-banana-pro": "nebula-ultra",
    "seedream-5.0-pro": "doubao-seedream-5-0-pro",
    "gpt-image-2.6-flare": "lib-image-2.6-a",
    "gpt-image-2.6-sunburst": "lib-image-2.6-s",
    "seedream-5.5": "doubao-seedream-5-5",
  },
  videoAliases: {
    "doubao-seedance-2-0-260128": "star-video2",
    "doubao-seedance-2-0-fast-260128": "star-video2-fast",
    "seedance-2.5": "star-video2.5",
    "seedance-2.5-flash": FLASH_MODEL,
    "kling-4.0": "kling-v4",
  },
  defaultCounts: { "mj-v8.2": 4, "mj-v8.1": 4, "mj-v7": 4, "mj-niji7": 4 },
  imageResolution: "2K",
  defaults: {
    [MAGI_MODEL]: { resolution: "1080p" },
    [FLASH_MODEL]: { ratio: "auto" },
    [DRAFT_MODEL]: { resolution: "480p", ratio: "auto" },
    "mj-v8.2": { resolution: "auto" },
    "mj-v8.1": { resolution: "auto" },
    "mj-v7": { resolution: "auto" },
    "mj-niji7": { resolution: "auto" },
    "MiniMax-Hailuo-H3": { resolution: "2K" },
    "wanx3.0": { resolution: "1080P", ratio: "auto" },
    "happy-horse-1.1": { resolution: "720P" },
    "happy-horse-1": { resolution: "720P" },
    "kling-v4": { resolution: "1080p" },
    "kling-v3-omni": { quality: "low" },
    "kling-video-o3": { quality: "low" },
  },
});
export const meta = plugin.meta;
export const native = {
  ...plugin.native,
  createTask: (ctx) => plugin.native.createTask(normalizeVideoEdit(ctx)),
  createJSONTask: (ctx) => plugin.native.createJSONTask(normalizeVideoEdit(ctx)),
  taskView(ctx, task) {
    const body = plugin.native.taskView(ctx, task);
    if (ctx.artifacts && Array.isArray(body.data.images)) {
      for (const [index, item] of body.data.images.entries()) {
        const artifact = ctx.artifacts["image_" + index] || ctx.artifacts["video_" + index];
        if (artifact) item.url = artifact.url;
      }
    }
    return body;
  },
};
export const protocols = {
  ...plugin.protocols,
  openai_video: {
    ...plugin.protocols.openai_video,
    decodeRequest: (ctx) => plugin.protocols.openai_video.decodeRequest(normalizeVideoEdit(ctx)),
  },
};

// Any2API 的 videoEdit2video 将缺省时长解析为 0。共享驱动只接受正时长。
function normalizeVideoEdit(ctx) {
  const body = ctx.body;
  if (!body || !["json", "multipart"].includes(body.kind)) return ctx;
  const json = body.kind === "json";
  const source = json ? body.value : body.fields;
  if (!source || typeof source !== "object" || Array.isArray(source)) return ctx;
  const field = (key) => json ? source[key] : source[key]?.length === 1 ? source[key][0] : undefined;
  const model = ctx.upstreamModel || ctx.model || field("capability_id") || field("model");
  if (!["star-video2.5", "seedance-2.5", FLASH_MODEL, "seedance-2.5-flash"].includes(model)) return ctx;
  let extra = field("extra") ?? field("extra_json");
  if (!json && typeof extra === "string") extra = JSON.parse(extra);
  if ((extra?.modeType ?? field("modeType")) !== "videoEdit2video") return ctx;
  const request = { ...source };
  for (const key of ["duration", "seconds"]) {
    const value = field(key);
    if (value === undefined) continue;
    if (value !== 0 && !((!json || key === "seconds") && value === "0")) throw new Error("视频编辑时长必须为 0（自动）");
    delete request[key];
  }
  if (field("ratio") === undefined && field("aspect_ratio") === undefined && (field("size") === undefined || field("size") === "auto"))
    request.ratio = json ? "auto" : ["auto"];
  return { ...ctx, body: { ...body, [json ? "value" : "fields"]: request } };
}

function validateCount(ctx) {
  const model = ctx.upstreamModel || ctx.model;
  const count = ctx.requestBody.payload.count;
  if (count === undefined) return;
  const allowed = [MAGI_MODEL, DRAFT_MODEL].includes(model) ? [1] :
    [FLASH_MODEL, "seedance-2.5-flash", "lib-image-2.6-a", "lib-image-2.6-s", "gpt-image-2.6-flare", "gpt-image-2.6-sunburst", "doubao-seedream-5-5", "seedream-5.5"].includes(model) ? [1, 2, 4] : null;
  if (allowed && !allowed.includes(count)) throw new Error("该 LibTV 模型的 count 必须为 " + allowed.join("、"));
}

export function buildSubmitRequest(ctx) {
  validateCount(ctx);
  return plugin.buildSubmitRequest(ctx);
}
export const parseSubmitResponse = plugin.parseSubmitResponse;
export const buildQueryRequest = plugin.buildQueryRequest;
export const parseTaskResult = plugin.parseTaskResult;
export function extractUsage(ctx) {
  validateCount(ctx);
  return plugin.extractUsage(ctx);
}
export const extractUsageOnComplete = plugin.extractUsageOnComplete;
export const listArtifacts = plugin.listArtifacts;
export function buildContentRequest(ctx) {
  const request = plugin.buildContentRequest(ctx);
  // Any2API 的受保护结果端点只接受 GET，宿主负责抑制 HEAD 响应体。
  if ([MAGI_MODEL, FLASH_MODEL, DRAFT_MODEL, "lib-image-2.6-a", "lib-image-2.6-s", "doubao-seedream-5-5"].includes(ctx.data?.data?.capability_id) &&
    ctx.upstream?.kind !== "new_api" && !request.credentialless) request.method = "GET";
  return request;
}
