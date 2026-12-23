import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, shallowMount } from '@vue/test-utils'
import DedicatedLineCard from '../DedicatedLineCard.vue'
import DedicatedLineBillHistory from '../DedicatedLineBillHistory.vue'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import type { DedicatedLineBillingSummary } from '@/api/dedicatedLine'

const api = vi.hoisted(() => ({ get: vi.fn(), post: vi.fn(), refreshUser: vi.fn(), showSuccess: vi.fn(), showError: vi.fn() }))
vi.mock('@/api/client', () => ({ apiClient: api }))
vi.mock('@/utils/format', () => ({ formatDateTime: (s: string) => s }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => api }))
vi.mock('@/stores/app', () => ({ useAppStore: () => api }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string, params?: object) => key + JSON.stringify(params ?? {}) }) }))

const line = {
  id: 12, name: 'Example', key_tail: 'ABCD', revision: 7, balance: '5.12345678', sale_price: '3', estimated_count: '45', failed: false,
  quota: { total: '15', remaining: '11.4', used: '3.6', unlimited: false }
}

const emptySummary: DedicatedLineBillingSummary = { unpaid_periods: 0, has_runpay: false, by_line: {} }
function mockDashboardReads(mine: unknown[] = [], summary = emptySummary) {
  api.get.mockImplementation((url: string) => Promise.resolve({
    data: String(url).endsWith('/billing-summary') ? summary : mine
  }))
}

describe('dedicated line dashboard', () => {
  beforeEach(() => { vi.resetAllMocks() })

  it('does not render an entry without an enabled binding', async () => {
    mockDashboardReads([])
    const w = shallowMount(DedicatedLineCard)
    await flushPromises()
    expect(w.find('section').exists()).toBe(false)
    expect(api.get).toHaveBeenCalledWith('/user/dedicated-line')
    expect(api.get).toHaveBeenCalledWith('/user/dedicated-line/billing-summary')
    w.unmount()
  })

  it('confirms the exact available amount and blocks repeat applications', async () => {
    let mineCalls = 0
    api.get.mockImplementation((url: string) => {
      if (String(url).endsWith('/billing-summary')) return Promise.resolve({ data: emptySummary })
      mineCalls++
      return Promise.resolve({ data: mineCalls === 1 ? [line] : [{ ...line, balance: '0', latest: { status: 'pending', amount: line.balance } }] })
    })
    api.post.mockResolvedValue({ data: null })
    const w = shallowMount(DedicatedLineCard)
    await flushPromises()
    expect(w.text()).toContain('$11.40')
    expect(w.text()).toContain('$3.00')
    expect(w.findAll('dt').map(label => label.text())).toEqual(expect.arrayContaining([
      'dedicatedLine.unitPrice{}',
      'dedicatedLine.estimatedCount{}'
    ]))
    expect(w.text()).not.toContain('dedicatedLine.sale{}')
    expect(w.text()).toContain('45')
    expect(w.text()).toContain('24%')
    await w.get('.btn-primary').trigger('click')
    expect(api.post).not.toHaveBeenCalled()
    const confirm = w.getComponent(ConfirmDialog)
    expect(confirm.props('message')).toContain('$5.12345678')
    confirm.vm.$emit('confirm')
    confirm.vm.$emit('confirm')
    await flushPromises()
    expect(api.post).toHaveBeenCalledTimes(1)
    expect(api.post).toHaveBeenCalledWith('/user/dedicated-line/transfers', { line_id: 12, revision: 7, balance: '5.12345678' })
    expect(api.refreshUser).toHaveBeenCalledOnce()
    expect(w.text()).toContain('dedicatedLine.pending')
    expect(w.get('.btn-primary').attributes('disabled')).toBeDefined()
    w.unmount()
  })

  it('offers a neutral retry when the first binding lookup fails', async () => {
    let mineCalls = 0
    api.get.mockImplementation((url: string) => {
      if (String(url).endsWith('/billing-summary')) return Promise.resolve({ data: emptySummary })
      mineCalls++
      return mineCalls === 1 ? Promise.reject(new Error('temporary')) : Promise.resolve({ data: [line] })
    })
    const w = shallowMount(DedicatedLineCard)
    await flushPromises()
    expect(w.find('section').exists()).toBe(false)
    expect(w.text()).toContain('dedicatedLine.dashboardError')
    await w.get('button').trigger('click')
    await flushPromises()
    expect(w.text()).toContain('$11.40')
    w.unmount()
  })

  it('shows each line price and estimate and transfers to the selected second line', async () => {
    const second = { ...line, id: 13, name: 'Second', revision: 2, sale_price: '0.25', estimated_count: '12345678901234567890' }
    let mineCalls = 0
    api.get.mockImplementation((url: string) => {
      if (String(url).endsWith('/billing-summary')) return Promise.resolve({ data: emptySummary })
      mineCalls++
      return Promise.resolve({ data: mineCalls === 1 ? [line, second] : [line, { ...second, latest: { status: 'pending', amount: line.balance } }] })
    })
    api.post.mockResolvedValue({ data: null })
    const w = shallowMount(DedicatedLineCard)
    await flushPromises()
    const cards = w.findAll('section')
    expect(cards).toHaveLength(2)
    expect(cards[0].text()).toContain('$3.00')
    expect(cards[0].text()).toContain('45')
    expect(cards[1].text()).toContain('$0.25')
    expect(cards[1].text()).toContain('12,345,678,901,234,567,890')
    await cards[1].get('.btn-primary').trigger('click')
    const confirm = w.getComponent(ConfirmDialog)
    expect(confirm.props('message')).toContain('Second')
    confirm.vm.$emit('confirm')
    await flushPromises()
    expect(api.post).toHaveBeenCalledWith('/user/dedicated-line/transfers', { line_id: 13, revision: 2, balance: line.balance })
    for (const button of w.findAll('section .btn-primary')) expect(button.attributes('disabled')).toBeDefined()
    w.unmount()
  })

  it('shows unlimited and unavailable estimates without inventing a count', async () => {
    mockDashboardReads([
      { ...line, quota: { ...line.quota, unlimited: true }, estimated_count: undefined },
      { ...line, id: 13, quota: undefined, estimated_count: undefined }
    ])
    const w = shallowMount(DedicatedLineCard)
    await flushPromises()
    expect(w.findAll('section')[0].text()).toContain('dedicatedLine.unlimited')
    expect(w.findAll('section')[1].text()).toContain('dedicatedLine.estimatedUnavailable')
    w.unmount()
  })

  it('labels stale results and hides the card after deactivation', async () => {
    let mineCalls = 0
    api.get.mockImplementation((url: string) => {
      if (String(url).endsWith('/billing-summary')) return Promise.resolve({ data: emptySummary })
      mineCalls++
      return Promise.resolve({ data: mineCalls === 1 ? [{ ...line, failed: true }] : [] })
    })
    const w = shallowMount(DedicatedLineCard)
    await flushPromises()
    expect(w.text()).toContain('dedicatedLine.stale')
    expect(w.text()).toContain('$11.40')
    await w.get('.btn-secondary').trigger('click')
    await flushPromises()
    expect(w.find('section').exists()).toBe(false)
    w.unmount()
  })

  it('keeps the previous key’s unpaid periods separate when a replacement reuses its line and tail', async () => {
    mockDashboardReads([{ ...line, name: 'Replacement', billing_mode: 'runpay', settlement_cycle: 'daily' }], {
      unpaid_periods: 2, has_runpay: true, by_line: { 12: { revision: 7, unpaid_periods: 0 } },
      previous_keys: [{ line_id: 12, anchor_bill_id: 32, name: 'Previous', key_tail: 'ABCD', unpaid_periods: 2 }]
    })
    const w = shallowMount(DedicatedLineCard)
    await flushPromises()
    const [current, previous] = w.findAll('section')
    expect(current.text()).toContain('Replacement')
    expect(current.text()).toContain('dedicatedLine.unpaidPeriods{"count":0}')
    expect(previous.text()).toContain('Previous · Key ••••ABCD')
    expect(previous.text()).toContain('dedicatedLine.unpaidPeriods{"count":2}')
    expect(previous.text()).not.toContain('$')
    await previous.get('button').trigger('click')
    expect(w.getComponent(DedicatedLineBillHistory).props('source')).toMatchObject({ line_id: 12, anchor_bill_id: 32 })
    w.unmount()
  })

  it.each([
    ['daily', 'usedToday', 'generatedToday', '9.60', '3.2', '3.2'],
    ['weekly', 'usedThisWeek', 'generatedThisWeek', '3703.7034', '1234.5678', '1,234.5678']
  ])('shows the %s runpay bill and masked key on the line card without balances', async (cycle, used, generated, amount, count, displayed) => {
    const runpay = {
      ...line,
      billing_mode: 'runpay',
      settlement_cycle: cycle,
      used_amount: amount,
      generated_count: count,
      quota: { total: '100', remaining: '90', used: '10', unlimited: false },
      balance: '99.00'
    }
    mockDashboardReads([runpay], { unpaid_periods: 2, has_runpay: true, by_line: { 12: { revision: 7, unpaid_periods: 2 } } })
    const w = shallowMount(DedicatedLineCard)
    await flushPromises()
    expect(w.findAll('section')).toHaveLength(1)
    const card = w.get('section')
    expect(card.text()).toContain('Example · Key ••••ABCD')
    expect(card.get('[role="status"]').text()).toContain('dedicatedLine.unpaidPeriods{"count":2}')
    expect(card.text()).toContain('dedicatedLine.' + cycle)
    expect(card.findAll('dt').map(label => label.text())).toEqual([
      'dedicatedLine.unitPrice{}', 'dedicatedLine.' + used + '{}', 'dedicatedLine.' + generated + '{}'
    ])
    expect(card.findAll('dd').map(value => value.text())).toEqual([
      '$3.00', cycle === 'weekly' ? '$3,703.7034' : '$9.60', displayed
    ])
    expect(card.text()).not.toMatch(/estimat/i)
    expect(card.text()).not.toContain('dedicatedLine.remaining')
    expect(card.text()).not.toContain('dedicatedLine.total')
    expect(card.text()).not.toContain('99.00')
    const buttons = card.findAll('button')
    expect(buttons).toHaveLength(3)
    expect(buttons[0].text()).toContain('dedicatedLine.runpayTitle')
    expect(buttons[1].text()).toContain('common.refresh')
    expect(buttons[2].text()).toContain('dedicatedLine.usage.history')
    w.unmount()
  })

  it('distinguishes a new runpay period with no usage from a pending update', async () => {
    const daily = { id: 21, revision: 4, key_tail: 'K001', billing_mode: 'runpay', settlement_cycle: 'daily', name: 'Daily', sale_price: '2' }
    mockDashboardReads([
      { ...daily, used_amount: '0', generated_count: '0' },
      { ...daily, id: 22, name: 'Weekly', settlement_cycle: 'weekly' }
    ], { unpaid_periods: 4, has_runpay: true, by_line: {
      21: { revision: 4, unpaid_periods: 1 }, 22: { revision: 4, unpaid_periods: 3 }
    } })
    const w = shallowMount(DedicatedLineCard)
    await flushPromises()
    expect(w.findAll('section')).toHaveLength(2)
    const [today, week] = w.findAll('section')
    expect(today.text()).toContain('dedicatedLine.unpaidPeriods{"count":1}')
    expect(week.text()).toContain('dedicatedLine.unpaidPeriods{"count":3}')
    expect(w.text()).not.toContain('dedicatedLine.unpaidPeriods{"count":4}')
    expect(today.findAll('dd').map(value => value.text())).toEqual(['$2.00', '$0.00', '0'])
    expect(week.findAll('dd').map(value => value.text())).toEqual(['$2.00', '—', '—'])
    expect(week.text()).toContain('dedicatedLine.periodPending')
    expect(week.text()).not.toMatch(/estimat/i)
    w.unmount()
  })

  it('never displays counts for a mismatched revision or an unavailable summary as zero', async () => {
    const current = { ...line, billing_mode: 'runpay', settlement_cycle: 'daily' }
    mockDashboardReads([current], { unpaid_periods: 5, has_runpay: true, by_line: { 12: { revision: 6, unpaid_periods: 5 } } })
    const w = shallowMount(DedicatedLineCard)
    await flushPromises()
    expect(w.text()).not.toContain('dedicatedLine.unpaidPeriods')
    api.get.mockResolvedValueOnce({ data: [current] }).mockRejectedValueOnce(new Error('temporary'))
    await w.get('.btn-secondary').trigger('click')
    await flushPromises()
    expect(w.text()).toContain('Example · Key ••••ABCD')
    expect(w.text()).not.toContain('dedicatedLine.unpaidPeriods')
    expect(w.text()).toContain('dedicatedLine.dashboardError')
    w.unmount()
  })
})

describe('customer runpay bill dialog', () => {
  const global = { stubs: { BaseDialog: { template: '<div><slot /></div>' }, ConfirmDialog: true, Icon: true } }
  const source = { id: 12, name: 'Current', revision: 7, key_tail: 'ABCD' }
  const old = { line_id: 12, anchor_bill_id: 50, name: 'Previous', key_tail: 'ABCD', unpaid_periods: 1 }
  const unpaid = {
    id: 50, period_start: '2026-12-20T16:00:00Z', period_end: '2026-12-27T16:00:00Z',
    amount: '1234.00000001', status: 'unpaid', review_required: true, cost_price: 'SECRET_COST'
  }
  const paid = { ...unpaid, id: 49, status: 'paid', amount: '12', review_required: false }
  const result = (items: typeof unpaid[], total = items.length, page = 1) => ({ data: { items, total, page, page_size: 10 } })
  beforeEach(() => { vi.resetAllMocks() })

  it('isolates model prices per line, displays imported totals and keeps costs out of bills', async () => {
    const model = { model: 'image-A', sale_price: '0.07', cost_price: '0.01234567' }
    mockDashboardReads([
      { ...line, id: 11, model_prices: [{ ...model, model: 'image-B' }] },
      { ...line, billing_mode: 'runpay', settlement_method: 'records', settlement_cycle: 'weekly',
        usage_count: 3, used_amount: '0.21', model_prices: [model] }
    ], { has_runpay: true, unpaid_periods: 1, by_line: { 12: { revision: 7, unpaid_periods: 1 } } })
    const w = mount(DedicatedLineCard, { global })
    await flushPromises()
    const [regular, runpay] = w.findAll('section')
    expect(regular.text()).toContain('image-B')
    expect(regular.text()).not.toContain('image-A')
    expect(runpay.text()).toContain('image-A')
    expect(runpay.text()).toContain('$0.07')
    expect(runpay.text()).not.toContain('image-B')
    expect(runpay.text()).not.toContain('dedicatedLine.remaining')
    expect(runpay.text()).toContain('dedicatedLine.models.weekCalls')
    expect(runpay.findAll('dd').slice(1).map(n => n.text())).toEqual(['$0.21', '3'])
    api.get.mockResolvedValueOnce({ data: { items: [{ ...unpaid, amount: '0.21', settlement_method: 'records',
      model_items: [{ ...model, count: 3, amount: '0.21' }] }], total: 1, page: 1, page_size: 10 } })
    await runpay.get('button[aria-haspopup="dialog"]').trigger('click')
    await flushPromises()
    const dialog = w.getComponent(DedicatedLineBillHistory)
    expect(dialog.text()).toContain('image-A')
    expect(dialog.text()).toContain('{"count":3} × $0.07 = $0.21')
    expect(w.text()).not.toContain(model.cost_price)
    w.unmount()
  })

  it('opens even at zero unpaid, switches to paid and selects a previous key by its own bill reference', async () => {
    mockDashboardReads([{ ...source, billing_mode: 'runpay', sale_price: '3', settlement_cycle: 'weekly' }], {
      has_runpay: true, unpaid_periods: 1, by_line: { 12: { revision: 7, unpaid_periods: 0 } }, previous_keys: [old]
    })
    const w = mount(DedicatedLineCard, { global })
    await flushPromises()
    expect(api.get).toHaveBeenCalledTimes(2)
    const [current, previous] = w.findAll('button[aria-haspopup="dialog"]')
    api.get.mockResolvedValueOnce(result([]))
    await current.trigger('click')
    await flushPromises()
    expect(api.get).toHaveBeenLastCalledWith('/user/dedicated-line/bills', {
      params: { line_id: 12, revision: 7, status: 'unpaid', page: 1, page_size: 10 }
    })
    const dialog = w.getComponent(DedicatedLineBillHistory)
    expect(dialog.text()).toContain('Current · Key ••••ABCD')
    expect(dialog.text()).toContain('dedicatedLine.bills.noUnpaid')
    api.get.mockResolvedValueOnce(result([paid]))
    await dialog.get('[aria-pressed="false"]').trigger('click')
    await flushPromises()
    expect(api.get).toHaveBeenLastCalledWith('/user/dedicated-line/bills', {
      params: { line_id: 12, revision: 7, status: 'paid', page: 1, page_size: 10 }
    })
    expect(dialog.get('tbody').text()).toContain('$12.00')
    expect(dialog.get('tbody').text()).toContain('dedicatedLine.bills.paid')
    dialog.vm.$emit('close')
    await flushPromises()
    api.get.mockResolvedValueOnce(result([unpaid]))
    await previous.trigger('click')
    await flushPromises()
    expect(api.get).toHaveBeenLastCalledWith('/user/dedicated-line/bills', {
      params: { line_id: 12, anchor_bill_id: 50, status: 'unpaid', page: 1, page_size: 10 }
    })
    const history = w.getComponent(DedicatedLineBillHistory)
    expect(history.text()).toContain('Previous · Key ••••ABCD')
    expect(history.text()).toContain('2026/12/21 00:00')
    expect(history.text()).toContain('2026/12/27 23:59')
    expect(history.text()).toContain('$1,234.00000001')
    expect(history.text()).toContain('dedicatedLine.bills.review')
    expect(history.text()).not.toContain('SECRET_COST')
    expect(history.text()).not.toContain('dedicatedLine.bills.markPaid')
    expect(api.post).not.toHaveBeenCalled()
    w.unmount()
  })

  it('pages only within the selected status and ignores a late response from another filter', async () => {
    let resolvePage!: (response: ReturnType<typeof result>) => void
    api.get.mockResolvedValueOnce(result([unpaid], 11))
      .mockImplementationOnce(() => new Promise(resolve => { resolvePage = resolve }))
      .mockResolvedValueOnce(result([paid]))
    const w = mount(DedicatedLineBillHistory, { props: { source }, global })
    await flushPromises()
    await w.findAll('button').find(b => b.text().includes('bills.next'))!.trigger('click')
    expect(api.get).toHaveBeenLastCalledWith('/user/dedicated-line/bills', {
      params: { line_id: 12, revision: 7, status: 'unpaid', page: 2, page_size: 10 }
    })
    await w.get('[aria-pressed="false"]').trigger('click')
    await flushPromises()
    resolvePage(result([unpaid], 11, 2))
    await flushPromises()
    expect(w.text()).toContain('$12.00')
    expect(w.text()).not.toContain('$1,234')
    expect(w.text()).not.toContain('bills.next')
    w.unmount()
  })

  it('clears stale bills on error and retries the active filter', async () => {
    api.get.mockResolvedValueOnce(result([unpaid])).mockRejectedValueOnce(new Error('private error')).mockResolvedValueOnce(result([]))
    const w = mount(DedicatedLineBillHistory, { props: { source }, global })
    await flushPromises()
    await w.get('[aria-pressed="false"]').trigger('click')
    await flushPromises()
    expect(w.get('[role=alert]').text()).toContain('bills.loadFailed')
    expect(w.find('table').exists()).toBe(false)
    expect(w.text()).not.toContain('private error')
    await w.get('.btn-secondary').trigger('click')
    await flushPromises()
    expect(w.text()).toContain('bills.noPaid')
    expect(w.find('[role=alert]').exists()).toBe(false)
    w.unmount()
  })
})
