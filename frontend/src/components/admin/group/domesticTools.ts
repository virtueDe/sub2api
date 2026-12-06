import type { DomesticToolConfig, DomesticToolName, GroupPlatform } from '@/types'

export const DOMESTIC_TOOL_PATHS: Record<DomesticToolName, string> = {
  search: '/v1/tools/searc',
  fetch: '/v1/tools/fetch',
  ocr: '/v1/tools/ocr',
  asr: '/v1/tools/asr',
  tts: '/v1/tools/tts'
}

export const DOMESTIC_TOOL_NAMES = Object.keys(DOMESTIC_TOOL_PATHS) as DomesticToolName[]

export interface DomesticToolFields {
  pathMode: 'default' | 'custom'
  path: string
  price: number | null
}

export type DomesticToolForm = Record<DomesticToolName, DomesticToolFields>

export function supportsDomesticTools(platform: GroupPlatform): boolean {
  return ['deepseek', 'kimi', 'zhipu', 'minimax'].includes(platform)
}

export function createDomesticToolForm(config?: DomesticToolConfig): DomesticToolForm {
  return Object.fromEntries(DOMESTIC_TOOL_NAMES.map(tool => {
    const path = config?.[tool]?.path || ''
    return [tool, {
      pathMode: path ? 'custom' : 'default',
      path,
      price: config?.[tool]?.price ?? null
    } satisfies DomesticToolFields]
  })) as DomesticToolForm
}

export function serializeDomesticToolForm(form: DomesticToolForm): DomesticToolConfig {
  const config: DomesticToolConfig = {}
  for (const tool of DOMESTIC_TOOL_NAMES) {
    const { pathMode, path, price } = form[tool]
    const customPath = pathMode === 'custom' ? path.trim() : ''
    if (customPath || price !== null) {
      config[tool] = { path: customPath || undefined, price }
    }
  }
  return config
}
