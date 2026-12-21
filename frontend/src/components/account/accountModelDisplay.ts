export type ModelSeriesTone = 'image' | 'flagship' | 'mainstream' | 'light' | 'legacy'

export interface ModelDisplayEntry {
  key: string
  from: string
  to: string
  isMapped: boolean
  shortLabel: string
  fullLabel: string
  tone: ModelSeriesTone
}

const IMAGE_MODEL_RE =
  /(?:^|[-_/])(image|imagen|dall-e|dalle|flux|midjourney|mj|ideogram|seedream|sunburst|flare|sora|veo|kling|vidu|video)(?:$|[-_./0-9])/i

const FLAGSHIP_TIER_RE = /(?:^|[-_/])(astra|opus|pro|max|ultra|sunburst)(?:$|[-_./0-9])/i
const MAINSTREAM_TIER_RE = /(?:^|[-_/])(sol|sonnet|plus|reasoner|r1|flare)(?:$|[-_./0-9])/i
const LIGHT_TIER_RE = /(?:^|[-_/])(luna|terra|flash|mini|nano|haiku|lite|fast)(?:$|[-_./0-9])/i

const LEGACY_GPT_RE = /^gpt-(?:[34]|5(?:\.\d+)?)(?:$|[-_])/i

export function extractModelVersion(model: string): [number, number] {
  const lower = model.toLowerCase()
  const match = lower.match(/(?:^|[-_/v])(\d+)(?:\.(\d+))?(?:$|[-_/])/)
  if (!match) return [-1, -1]
  const major = Number.parseInt(match[1], 10)
  const minor = match[2] != null ? Number.parseInt(match[2], 10) : 0
  return [Number.isFinite(major) ? major : -1, Number.isFinite(minor) ? minor : 0]
}

export function getModelTierRank(model: string): number {
  const lower = model.toLowerCase()
  if (FLAGSHIP_TIER_RE.test(lower)) return 4
  if (MAINSTREAM_TIER_RE.test(lower)) return 3
  if (LIGHT_TIER_RE.test(lower)) return 1
  return 2
}

export function isImageOrMediaModel(model: string): boolean {
  return IMAGE_MODEL_RE.test(model.toLowerCase())
}

export function classifyModelTone(model: string): ModelSeriesTone {
  const lower = model.toLowerCase()
  if (isImageOrMediaModel(lower)) return 'image'
  if (LEGACY_GPT_RE.test(lower)) return 'legacy'
  if (FLAGSHIP_TIER_RE.test(lower)) return 'flagship'
  if (MAINSTREAM_TIER_RE.test(lower)) return 'mainstream'
  if (LIGHT_TIER_RE.test(lower)) return 'light'
  return 'legacy'
}

export function compareModelsByStrength(a: string, b: string): number {
  const aMedia = isImageOrMediaModel(a)
  const bMedia = isImageOrMediaModel(b)
  if (aMedia !== bMedia) {
    return aMedia ? 1 : -1
  }

  const [aMaj, aMin] = extractModelVersion(a)
  const [bMaj, bMin] = extractModelVersion(b)
  if (aMaj !== bMaj) return bMaj - aMaj
  if (aMin !== bMin) return bMin - aMin

  const tierDiff = getModelTierRank(b) - getModelTierRank(a)
  if (tierDiff !== 0) return tierDiff

  return a.localeCompare(b)
}

export function buildModelDisplayEntries(
  credentials: Record<string, unknown> | undefined,
  extra: Record<string, unknown> | undefined
): ModelDisplayEntry[] {
  const rawMapping = credentials?.model_mapping
  const list: ModelDisplayEntry[] = []

  if (rawMapping && typeof rawMapping === 'object' && !Array.isArray(rawMapping)) {
    const pairs = Object.entries(rawMapping as Record<string, unknown>)
      .map(([k, v]) => [k.trim(), typeof v === 'string' ? v.trim() : ''] as const)
      .filter(([k]) => k.length > 0)
      .sort(([aFrom, aTo], [bFrom, bTo]) =>
        compareModelsByStrength(aTo || aFrom, bTo || bFrom) || aFrom.localeCompare(bFrom)
      )

    for (const [from, to] of pairs) {
      const target = to || from
      const isMapped = to.length > 0 && to !== from
      const fullLabel = isMapped ? `${from} -> ${to}` : from
      list.push({
        key: `${from}=>${target}`,
        from,
        to: target,
        isMapped,
        shortLabel: fullLabel,
        fullLabel,
        tone: classifyModelTone(target)
      })
    }
  }

  if (list.length === 0) {
    const allowed = extra?.allowed_models
    if (Array.isArray(allowed)) {
      const seen = new Set<string>()
      const models = allowed
        .filter((item): item is string => typeof item === 'string')
        .map((item) => item.trim())
        .filter((item) => item.length > 0)
        .sort(compareModelsByStrength)

      for (const model of models) {
        if (seen.has(model)) continue
        seen.add(model)
        list.push({
          key: model,
          from: model,
          to: model,
          isMapped: false,
          shortLabel: model,
          fullLabel: model,
          tone: classifyModelTone(model)
        })
      }
    }
  }

  return list
}
