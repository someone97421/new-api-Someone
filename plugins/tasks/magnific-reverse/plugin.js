// 此插件驱动 Any2API Magnific 图片、视频和 3D 任务，官方 /v1/ai 接口由 magnific 插件提供。
const plugin = createAny2API({
  key: "magnific-reverse",
  name: "Magnific Reverse",
  icon: "MR",
  workflow: true,
  frameUploads: true,
  workflowCountLimit: 4,
  singleVideoModels: ["happy-horse-1-edit"],
  extraField: "extra_json",
  countField: "",
  fields: ["capability_id", "prompt", "model", "resolution", "ratio", "duration", "async"],
  images: [
    "magnific-workflow-image",
    "gpt-2-6",
    "gpt-2.5",
    "gpt-2",
    "imagen-nano-banana-2-1",
    "imagen-nano-banana-2-flash",
    "imagen-nano-banana-2",
    "flux-3-image",
    "ideogram-4-5",
    "flux-2-max",
    "seedream-5-5",
    "seedream-5-pro",
    "luma-uni-1",
  ],
  videos: [
    "magnific-workflow-video",
    "wan-3-0",
    "wan-3-0-prime",
    "minimax-video-3_0",
    "minimax-video-3_0-max",
    "bytedance-seedance-pro-2.5",
    "bytedance-seedance-flash-2.5",
    "gemini-omni-1_1",
    "bytedance-seedance-pro-2.0",
    "bytedance-seedance-fast-2.0",
    "bytedance-seedance-mini-2.0",
    "kling-40",
    "kling-40-omni",
    "kling-30",
    "kling-omni3",
    "kling-30-turbo",
    "happy-horse-1-1",
    "happy-horse-1-edit",
  ],
  model3d: {
    capabilityId: "magnific-image-to-3d",
    defaultModel: "tripo-v31",
    models: {
      "tripo-v31": { maxReferences: 4, textPromptLimit: 1024 },
      "tripo-p1": { maxReferences: 4 },
      "tripo-p2": { maxReferences: 4 },
      "trellis-2": { maxReferences: 1 },
      "meshy-7.1": { maxReferences: 4, textPromptLimit: 800 },
      "meshy-t2": { maxReferences: 1, textPromptLimit: 800 },
      "meshy-6": { maxReferences: 4, textPromptLimit: 800 },
      "meshy-6-lite": { maxReferences: 4, textPromptLimit: 800 },
      "hi3d-v3.0": { maxReferences: 4 },
      "hi3d-v2.1": { maxReferences: 4 },
      "hi3d-portrait-v2.1": { maxReferences: 4 },
      "hunyuan-v3.1-pro": { maxReferences: 4, textPromptLimit: 1024, multiviewRequiresFront: true },
    },
  },
  imageAliases: {
    "gpt-image-2": "gpt-2",
    "gpt-image-2.5-sunburst": "gpt-2.5",
    "gpt-image-2.6": "gpt-2-6",
    "nano-banana-2.1": "imagen-nano-banana-2-1",
    "nano-banana-2": "imagen-nano-banana-2-flash",
    "nano-banana-pro": "imagen-nano-banana-2",
    "seedream-5.0-pro": "seedream-5-pro",
    "seedream-5.5": "seedream-5-5",
  },
  videoAliases: {
    "doubao-seedance-2-0-260128": "bytedance-seedance-pro-2.0",
    "doubao-seedance-2-0-fast-260128": "bytedance-seedance-fast-2.0",
    "seedance-2.5": "bytedance-seedance-pro-2.5",
    "seedance-2.5-flash": "bytedance-seedance-flash-2.5",
    "kling-4.0": "kling-40",
  },
  imageResolution: "2K",
  defaults: {
    "magnific-workflow-image": { resolution: "1K" },
    "gpt-2-6": { resolution: "1K" },
    "seedream-5-5": { resolution: "1K" },
    "flux-2-max": { resolution: "1K" },
    "minimax-video-3_0": { resolution: "768p", ratio: "21:9" },
    "minimax-video-3_0-max": { resolution: "768p", ratio: "21:9" },
    "bytedance-seedance-pro-2.5": { ratio: "21:9" },
    "bytedance-seedance-flash-2.5": { resolution: "720p", ratio: "21:9" },
    "luma-uni-1": { ratio: "16:9" },
  },
});
export const meta = plugin.meta;
export const native = plugin.native;
export const protocols = plugin.protocols;
export const buildSubmitRequest = plugin.buildSubmitRequest;
export const parseSubmitResponse = plugin.parseSubmitResponse;
export const buildQueryRequest = plugin.buildQueryRequest;
export const parseTaskResult = plugin.parseTaskResult;
export const extractUsage = plugin.extractUsage;
export const extractUsageOnComplete = plugin.extractUsageOnComplete;
export const listArtifacts = plugin.listArtifacts;
export const buildContentRequest = plugin.buildContentRequest;
