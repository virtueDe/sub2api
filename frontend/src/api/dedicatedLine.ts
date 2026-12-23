import { apiClient } from './client'

export interface LineModelPrice {
  model: string
  cost_price?: string
  sale_price?: string
}

export interface LineModelItem {
  model: string
  count: number
  sale_price: string
  amount: string
}

export interface LineRecordPeriod {
  period_start: string
  period_end: string
  usage_count: number
  amount: string
  model_items: LineModelItem[]
}

interface LineFields {
  name: string
  endpoint: string
  cost_price: string
  sale_price: string
  billing_mode: 'quota' | 'runpay'
  settlement_cycle: 'daily' | 'weekly'
  settlement_method?: 'quota' | 'records'
  model_prices?: LineModelPrice[]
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

export interface DedicatedLineBill {
  settlement_method?: 'quota' | 'records'
  usage_count?: number
  model_items?: (LineModelItem & { cost_price: string })[]
  id: number
  line_id: number
  line_name: string
  key_tail: string
  settlement_cycle: 'daily' | 'weekly'
  period_start: string
  period_end: string
  used_units: number
  cost_price: string
  sale_price: string
  amount: string
  status: 'unpaid' | 'paid'
  review_required: boolean
  generated_at: string
  settled_at?: string
  settled_by?: number
}

export interface DedicatedLineBillPage {
  items: DedicatedLineBill[]
  total: number
  page: number
  page_size: number
}

export type MyRunpayBill = Pick<DedicatedLineBill, 'id' | 'period_start' | 'period_end' | 'amount' | 'status' | 'review_required' | 'settlement_method'> & { model_items?: LineModelItem[] }
export type MyRunpayBillPage = Omit<DedicatedLineBillPage, 'items'> & { items: MyRunpayBill[] }
export type MyRunpayBillSource = Pick<MyLine, 'id' | 'revision' | 'name' | 'key_tail'> | PreviousRunpayKey

interface PreviousRunpayKey {
  line_id: number
  anchor_bill_id: number
  name: string
  key_tail: string
  unpaid_periods: number
}

export interface DedicatedLineBillingSummary {
  unpaid_periods: number
  has_runpay: boolean
  by_line: Record<number, { revision: number; unpaid_periods: number }>
  previous_keys?: PreviousRunpayKey[]
}

export interface MyLine {
  model_prices?: Pick<LineModelPrice, 'model' | 'sale_price'>[]
  settlement_method?: 'quota' | 'records'
  usage_count?: number
  id: number
  name: string
  key_tail?: string
  sale_price: string
  estimated_count?: string
  billing_mode?: 'quota' | 'runpay'
  settlement_cycle?: 'daily' | 'weekly'
  used_amount?: string
  generated_count?: string
  balance?: string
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
  async billingSummary() {
    return (await apiClient.get<DedicatedLineBillingSummary>(`${mine}/billing-summary`)).data
  },
  async myBills(source: MyRunpayBillSource, status: MyRunpayBill['status'], page: number, pageSize = 10) {
    const key = 'anchor_bill_id' in source
      ? { line_id: source.line_id, anchor_bill_id: source.anchor_bill_id }
      : { line_id: source.id, revision: source.revision }
    return (await apiClient.get<MyRunpayBillPage>(`${mine}/bills`, {
      params: { ...key, status, page, page_size: pageSize }
    })).data
  },
  async transfer({ id, revision, balance }: MyLine) {
    await apiClient.post(`${mine}/transfers`, { line_id: id, revision, balance })
  },
  async config(id: number) {
    return (await apiClient.get<LineConfig[]>(config(id))).data
  },
  async bills(id: number, page: number, pageSize = 20) {
    return (await apiClient.get<DedicatedLineBillPage>(`${config(id)}/bills`, { params: { page, page_size: pageSize } })).data
  },
  async settleBill(userId: number, bill: DedicatedLineBill) {
    const count = bill.settlement_method === 'records' ? `?usage_count=${bill.usage_count}` : ''
    await apiClient.post(`${config(userId)}/bills/${bill.id}/settle${count}`)
  },
  async models(id: number, { line_id, revision, endpoint, key }: LineDraft) {
    return (await apiClient.post<string[]>(`${config(id)}/models`, { line_id, revision, endpoint, key })).data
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

const billTime = new Intl.DateTimeFormat('zh-CN', {
  timeZone: 'Asia/Shanghai', year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hourCycle: 'h23'
})

export function formatLineBillTime(timestamp: string, exclusiveEnd = false) {
  return billTime.format(new Date(timestamp).getTime() - (exclusiveEnd ? 1 : 0))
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
  const [integer, fraction] = units.split('.')
  const grouped = integer.replace(/\B(?=(\d{3})+(?!\d))/g, ',')
  return fraction ? grouped + '.' + fraction : grouped
}
