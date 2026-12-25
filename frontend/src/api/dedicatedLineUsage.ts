import { apiClient } from './client'
import type { PaginatedResponse } from '@/types'
import type { LineRecordPeriod } from './dedicatedLine'

export interface LineUsageRecord {
  used_at: string
  type: string
  group: string
  model: string
  stream: boolean
  input_tokens: number
  output_tokens: number
  cache_read: number
  cache_write: number
  duration: string
  ip: string
  request_id: string
  details: string
}

interface LineUsagePeriod {
  start: string
  end: string
  count: number
  token_name: string
}

export interface LineUsageBatch extends LineUsagePeriod {
  id: number
  line_id: number
  line_name: string
  imported_at: string
}

export interface LineUsagePreview extends LineUsagePeriod {
  upload_id: string
  actual_start: string
  actual_end: string
  billing_periods?: LineRecordPeriod[]
  preview_token: string
  records: LineUsageRecord[]
}

export interface LineUsageUpload {
  file: File
  line_id: number
  start: string
  end: string
  revision: number
}

interface UsageJob {
  upload_id: string
  state: 'ready' | 'queued' | 'writing' | 'done'
  processed: number
  batch?: LineUsageBatch
}

const chunkBytes = 4 * 1024 * 1024
const multipart = { headers: { 'Content-Type': 'multipart/form-data' }, timeout: 120000 }
const adminUsage = (id: number) => `/admin/dedicated-lines/users/${id}/usage`

// 429 is returned before this chunk is consumed. A timeout is ambiguous:
// never send the same bytes or a publication again without knowing the outcome.
async function withRateLimit<T>(request: () => Promise<T>, signal?: AbortSignal): Promise<T> {
  for (let attempt = 0; ; attempt++) {
    signal?.throwIfAborted()
    try {
      return await request()
    } catch (error) {
      const { status, retry_after_seconds } = error as { status?: number; retry_after_seconds?: number }
      if (status !== 429 || attempt >= 6) throw error
      const delay = Math.min(65, Math.max(1, retry_after_seconds || 2 ** attempt))
      await new Promise(resolve => setTimeout(resolve, delay * 1000))
    }
  }
}

function usageForm(data: LineUsageUpload) {
  const form = new FormData()
  form.append('line_id', String(data.line_id))
  form.append('start', data.start)
  form.append('end', data.end)
  form.append('revision', String(data.revision))
  return form
}

async function discard(id: number, uploadID: string) {
  if (!uploadID) return
  try {
    await apiClient.delete(`${adminUsage(id)}/preview/${encodeURIComponent(uploadID)}`)
  } catch {
    // The server also expires abandoned uploads and previews.
    console.warn('Could not discard the dedicated line preview immediately')
  }
}

const mine = '/user/dedicated-line/usage'

export const lineUsageAPI = {
  discard,
  async importedDates(id: number, lineID: number, revision: number, signal: AbortSignal) {
    return (await apiClient.get<string[]>(`${adminUsage(id)}/dates`, {
      params: { line_id: lineID, revision }, signal
    })).data
  },
  async preview(id: number, data: LineUsageUpload, progress: (percent: number) => void, signal: AbortSignal) {
    let uploadID = ''
    const file = data.file
    try {
      for (let offset = 0; offset < file.size; offset += chunkBytes) {
        const end = Math.min(file.size, offset + chunkBytes)
        const form = usageForm(data)
        form.append('file', file.slice(offset, end), 'usage.csv')
        form.append('offset', String(offset))
        form.append('total_bytes', String(file.size))
        if (uploadID) form.append('upload_id', uploadID)
        const { data: part } = await withRateLimit(
          () => apiClient.post<LineUsagePreview>(`${adminUsage(id)}/preview`, form, { ...multipart, signal }), signal
        )
        if (!part.upload_id || (uploadID && part.upload_id !== uploadID)) throw new Error()
        uploadID = part.upload_id
        progress(Math.floor(end * 100 / file.size))
        if (end === file.size && part.preview_token && part.records?.length) return part
      }
      throw new Error()
    } catch (error) {
      if (uploadID) void discard(id, uploadID)
      throw error
    }
  },
  async publish(id: number, data: LineUsageUpload, preview: LineUsagePreview, progress: (job: UsageJob) => void) {
    const form = usageForm(data)
    form.append('preview_token', preview.preview_token)
    const base = adminUsage(id)
    const read = () => withRateLimit(() => apiClient.get<UsageJob>(`${base}/import/${encodeURIComponent(preview.upload_id)}`))
    let job: UsageJob
    try {
      job = (await withRateLimit(() => apiClient.post<UsageJob>(`${base}/import`, form, multipart))).data
    } catch (error) {
      const status = (error as { status?: number }).status
      if (status && status < 500) throw error
      // The POST may have succeeded even if the browser lost the response.
      job = (await read()).data
      if (job.state === 'ready') throw error
    }
    let failures = 0
    while (job.state === 'queued' || job.state === 'writing') {
      progress(job)
      await new Promise(resolve => setTimeout(resolve, 1500))
      try {
        job = (await read()).data
        failures = 0
      } catch (error) {
        const status = (error as { status?: number }).status
        if ((status && status < 500) || ++failures >= 4) throw error
      }
    }
    if (job.state !== 'done' || !job.batch) throw new Error()
    return job.batch
  },
  async batches() {
    return (await apiClient.get<LineUsageBatch[]>(mine)).data
  },
  async records(id: number, page: number, pageSize: number) {
    return (await apiClient.get<PaginatedResponse<LineUsageRecord>>(`${mine}/${id}`, {
      params: { page, page_size: pageSize }
    })).data
  }
}
