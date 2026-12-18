import { apiClient } from './client'

interface LineFields {
  name: string
  endpoint: string
  cost_price: string
  sale_price: string
  revision: number
}

export interface LineConfig extends LineFields {
  id: number
  key_tail: string
  enabled: boolean
  pending: boolean
}

export interface LineDraft extends LineFields {
  line_id: number
  key: string
}

interface SaleQuota {
  total: string
  remaining: string
  used: string
  unlimited: boolean
}

export interface LinePreview extends SaleQuota {
  cost_remaining: string
  key_tail: string
}

interface Transfer {
  id: number
  amount: string
  status: 'pending' | 'completed' | 'returned'
  created_at: string
  processed_at?: string
}

export interface PendingLineTransfer extends Transfer {
  user_id: number
  email: string
  name: string
  key_tail: string
  cost_units: string
}

export interface MyLine {
  id: number
  name: string
  key_tail: string
  sale_price: string
  estimated_count?: string
  balance: string
  revision: number
  checked_at?: string
  failed: boolean
  quota?: SaleQuota
  latest?: Transfer
}

const admin = '/admin/dedicated-lines'
const mine = '/user/dedicated-line'
const config = (id: number) => `${admin}/users/${id}`

export const dedicatedLineAPI = {
  async mine() {
    return (await apiClient.get<MyLine[]>(mine)).data
  },
  async transfer({ id, revision, balance }: MyLine) {
    await apiClient.post(`${mine}/transfers`, { line_id: id, revision, balance })
  },
  async config(id: number) {
    return (await apiClient.get<LineConfig[]>(config(id))).data
  },
  async test(id: number, draft: LineDraft) {
    return (await apiClient.post<LinePreview>(`${config(id)}/test`, draft)).data
  },
  async save(id: number, draft: LineDraft) {
    await apiClient.put(config(id), draft)
  },
  async disable(id: number, lineId: number, revision: number) {
    await apiClient.post(`${config(id)}/disable`, { line_id: lineId, revision })
  },
  async pending() {
    return (await apiClient.get<PendingLineTransfer[]>(`${admin}/transfers`)).data
  },
  async resolve(id: number, action: 'complete' | 'return') {
    await apiClient.post(`${admin}/transfers/${id}`, { action })
  }
}

export function lineMoney(value: string) {
  const [integer, fraction = ''] = value.split('.')
  return '$' + integer.replace(/\B(?=(\d{3})+(?!\d))/g, ',') + '.' + fraction.padEnd(2, '0')
}

export function lineCreditUSD(units: string) {
  const cents = (BigInt(units) * 100n + 250000n) / 500000n
  const amount = `${cents / 100n}.${(cents % 100n).toString().padStart(2, '0')}`
  return lineMoney(amount)
}

export function lineUnits(units: string) {
  return units.replace(/\B(?=(\d{3})+(?!\d))/g, ',')
}
