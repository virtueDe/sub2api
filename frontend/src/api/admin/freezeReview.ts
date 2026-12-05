import { apiClient } from '../client'
import type { PaginatedResponse } from '@/types'

export type FreezeReviewStatus = 'pending' | 'releasing' | 'released'
export const MAX_FREEZE_REVIEW_BATCH_SIZE = 100

export interface FreezeReviewReleaseResult {
  id: number
  status: 'released' | 'conflict' | 'unconfirmed'
}

export interface FreezeReviewRecord {
  id: number
  request_id: string
  user_id: number
  user_email: string
  username: string
  amount: string
  requested_at: string
  group_id: number | null
  group_name: string
  account_id: number | null
  account_name: string
  status: FreezeReviewStatus
  reason: string
  can_release: boolean
  released_by: number | null
  releaser: string
  release_reason: string
  released_at: string | null
}

export interface FreezeReviewFilters {
  user?: string
  group_id?: number
  start_date?: string
  end_date?: string
  status?: FreezeReviewStatus
}

const path = '/admin/freeze-review'

export const freezeReviewAPI = {
  async list(params: FreezeReviewFilters & { page: number; page_size: number }, signal: AbortSignal) {
    const { data } = await apiClient.get<PaginatedResponse<FreezeReviewRecord>>(path, { params, signal })
    return data
  },
  async groups(signal: AbortSignal) {
    const { data } = await apiClient.get<{ id: number; name: string }[]>(`${path}/groups`, { signal })
    return data
  },
  async release(id: number, reason: string) {
    await apiClient.post(`${path}/${id}/release`, { reason })
  },
  async batchRelease(ids: number[], reason: string) {
    const { data } = await apiClient.post<FreezeReviewReleaseResult[]>(`${path}/batch-release`, { ids, reason }, { timeout: 60_000 })
    return data
  }
}
