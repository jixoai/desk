/**
 * 选择一个链路要请求的 codec。
 *
 * 两端能力都要满足：宿主只对外提供它能硬件编码的 lane（由 bridge 的 /codecs 给出），
 * 浏览器只解得了自己支持的 codec。这里先按偏好求交集，求不到就退回 H.264——
 * 它是最稳妥的兜底，任何浏览器都解得了。
 */

/** 偏好顺序：同等条件下 AV1 最省带宽，其次 HEVC，H.264 兜底。 */
export const CODEC_PREFERENCE = ['av1', 'hevc', 'h264'] as const;

export type PreferredCodec = (typeof CODEC_PREFERENCE)[number];

const MIME: Record<PreferredCodec, string> = {
  av1: 'video/av1',
  hevc: 'video/h265',
  h264: 'video/h264',
};

/**
 * @param advertised 宿主声明可提供的 codec
 * @param decodable 本浏览器可解码的 MIME；null 表示无法探测（此时只按宿主能力选）
 */
export function pickCodec(advertised: readonly string[], decodable: ReadonlySet<string> | null): PreferredCodec {
  for (const candidate of CODEC_PREFERENCE) {
    if (!advertised.includes(candidate)) continue;
    // 探测不到能力时不该因此排除候选：浏览器隐藏了能力清单，仍可能解得了。
    if (decodable && !decodable.has(MIME[candidate])) continue;
    return candidate;
  }
  return 'h264';
}

/** 该 codec 对应的 WebRTC MIME，供排序与诊断复用。 */
export function codecMime(codec: string): string {
  return MIME[codec as PreferredCodec] ?? MIME.h264;
}
