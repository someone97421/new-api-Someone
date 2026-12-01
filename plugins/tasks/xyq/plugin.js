// 模型来自 Any2API XYQ capability registry。
const plugin = createAny2API({
  key: "xyq",
  name: "小云雀",
  icon: "XY",
  extraField: "extra",
  extraImageCounts: [1, 2, 4],
  audios: ["seed_audio", "qwen_tts"],
  countField: "",
  canonicalModels: { "Seedance_2.0_mini": "seedance_2.0_mini", "Seedance_2.5_flash": "seedance_2.5_flash", "Seedance_2.5_draft": "seedance_2.5_draft" },
  fields: ["capability_id", "prompt", "model", "resolution", "ratio", "duration", "seed", "async"],
  images: [
    "seedream_5.5", "seedream_5.0_flash", "seedream_5.0_pro", "seedream_5.0", "seedream_4.3", "seedream_4.5", "seedream_4.1", "seedream_4",
    "nova2", "nova2_1", "nova_pro", "gpt_image_2", "gpt_image_2_5_sunburst", "gpt_image_2_5_flare", "ali_midjourney_8_2",
    "anydream_2", "anycook_1_standard", "anycook_1_creative", "qwen_image_3.0_pro", "qwen_image_3.0",
  ],
  videos: [
    "Seedance_2.5",
    "Seedance_2.5_flash", "Seedance_2.5_draft", "wan3.0", "happyhorse-1.1", "Seedance_1.0_fast",
    "Seedance_2.0_mini_lite",
    "Seedance_2.0_mini",
    "seedance2.0_fast_vision",
    "seedance2.0_vision",
    "seedance2.0_fast_direct",
    "seedance2.0_direct",
  ],
  imageAliases: {
    "gpt-image-2": "gpt_image_2", "gpt-image-2.5-sunburst": "gpt_image_2_5_sunburst", "gpt-image-2.5-flare": "gpt_image_2_5_flare",
    "nano-banana-2": "nova2", "nano-banana-2.1": "nova2_1", "nano-banana-pro": "nova_pro", "nano_banana_pro_1": "nova_pro",
    "seedream-5.0-pro": "seedream_5.0_pro", "seedream-5.5": "seedream_5.5", "seedream-5.0-flash": "seedream_5.0_flash",
  },
  videoAliases: {
    "seedance_2.0_mini": "Seedance_2.0_mini",
    "seedance_2.5_flash": "Seedance_2.5_flash", "seedance-2.5-flash": "Seedance_2.5_flash", "seedance_2.5_draft": "Seedance_2.5_draft",
    "doubao-seedance-2-0-260128": "seedance2.0_direct",
    "doubao-seedance-2-0-fast-260128": "seedance2.0_fast_direct",
    "seedance-2.5": "Seedance_2.5",
  },
  // 空值由 XYQ 跟随当前模型的目录默认值（包括 1.5K、3K 和自适应比例）。
  catalogDefaults: true,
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
