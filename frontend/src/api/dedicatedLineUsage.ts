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

async function uploadUsage<T>(id: number, data: LineUsageUpload, action: 'preview' | 'import', token?: string) {
  const form = new FormData()
  form.append('file', data.file)
  form.append('line_id', String(data.line_id))
  form.append('start', data.start)
  form.append('end', data.end)
  form.append('revision', String(data.revision))
  if (token) form.append('preview_token', token)
  return (await apiClient.post<T>(`/admin/dedicated-lines/users/${id}/usage/${action}`, form, {
    headers: { 'Content-Type': 'multipart/form-data' },
    timeout: 120000
  })).data
}

const mine = '/user/dedicated-line/usage'

export const lineUsageAPI = {
  preview(id: number, data: LineUsageUpload) {
    return uploadUsage<LineUsagePreview>(id, data, 'preview')
  },
  publish(id: number, data: LineUsageUpload, token: string) {
    return uploadUsage<LineUsageBatch>(id, data, 'import', token)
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
