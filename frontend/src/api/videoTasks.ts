import { apiClient } from './client'
import type { PaginatedResponse } from '@/types'

export type VideoTaskStatus = 'in_progress' | 'succeeded' | 'failed'

interface VideoTaskInput {
  prompts: string[]
  references: string[]
}

export interface VideoTask {
  id: number
  user_id: number
  owner: string
  group_name: string
  model: string
  task_id: string
  submitted_at: string
  finished_at: string | null
  status: VideoTaskStatus
  progress: number | null
  estimated_cost: number | null
  actual_cost: number | null
  can_download?: boolean
  detail?: {
    original: VideoTaskInput
    upstream: VideoTaskInput
    upstream_parameters?: string
    results: string[]
    failure?: string
  }
}

export interface VideoTaskFilters {
  page: number
  page_size: number
  task_id?: string
  user_email?: string
  model?: string
  group_id?: number
  status?: VideoTaskStatus
  start_date?: string
  end_date?: string
}

export interface VideoTaskOptions {
  models: string[]
  groups: { id: number; name: string }[]
}

export function videoTasksAPI(admin: boolean) {
  const path = admin ? '/admin/video-tasks' : '/video-tasks'
  return {
    async list(params: VideoTaskFilters, signal: AbortSignal) {
      const { data } = await apiClient.get<PaginatedResponse<VideoTask>>(path, { params, signal })
      return data
    },
    async options(signal: AbortSignal) {
      const { data } = await apiClient.get<VideoTaskOptions>(`${path}/options`, { signal })
      return data
    },
    async detail(id: number, signal: AbortSignal) {
      const { data } = await apiClient.get<VideoTask>(`${path}/${id}`, { signal })
      return data
    },
    async download(id: number, signal: AbortSignal, inline = false) {
      const { data } = await apiClient.get<Blob>(`${path}/${id}/content`, {
        params: inline ? { inline: 1 } : undefined,
        responseType: 'blob',
        timeout: 120000,
        signal
      })
      return data
    }
  }
}
