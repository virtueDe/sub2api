import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import DedicatedLineModal from '../DedicatedLineModal.vue'
import DedicatedLineUsageImport from '../DedicatedLineUsageImport.vue'
import DedicatedLineCard from '@/components/user/dashboard/DedicatedLineCard.vue'
import DedicatedLineUsageHistory from '@/components/user/dashboard/DedicatedLineUsageHistory.vue'
import Pagination from '@/components/common/Pagination.vue'
import type { AdminUser } from '@/types'
import { lineUsageAPI } from '@/api/dedicatedLineUsage'

const api = vi.hoisted(() => ({ get: vi.fn(), post: vi.fn(), delete: vi.fn(), showSuccess: vi.fn(), showError: vi.fn() }))
vi.mock('@/api/client', () => ({ apiClient: api }))
vi.mock('@/utils/format', () => ({ formatDateTime: (s: string) => s }))
vi.mock('@/stores/app', () => ({ useAppStore: () => api }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => api }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string, params?: object) => key + JSON.stringify(params ?? {}) }) }))
const global = { stubs: { BaseDialog: { template: '<div><slot/><slot name="footer"/></div>' }, ConfirmDialog: true, Pagination: true } }

const user = { id: 19, email: 'target@example.test' } as AdminUser
const config = { id: 5, name: 'A', enabled: true, revision: 2, key_tail: '4321', cost_price: '1', sale_price: '2', endpoint: 'https://example.test', pending: false }
const row = {
  used_at: '2026-12-17 15:05:30', type: '消耗', model: 'demo-model', group: 'demo-group', stream: false,
  input_tokens: 92, output_tokens: 4224, cache_read: 0, cache_write: 0, duration: '86s', details: '大小 2048x2048, 品质 max',
  request_id: 'request-1', ip: '192.0.2.1', fee: 'SECRET_FEE'
}
const batch = { id: 5, line_id: 5, line_name: 'A', token_name: 'demo-token', start: '2026-12-11 00:00:00', end: '2026-12-17 23:59:59', count: 21, imported_at: '2026-12-18T00:00:00Z' }
const preview = { ...batch, upload_id: 'upload', preview_token: 'receipt', actual_start: batch.start, actual_end: batch.end, records: Array.from({ length: 21 }, (_, i) => ({ ...row, request_id: String(i), model: 'model-' + i })) }
const done = { state: 'done', upload_id: 'upload', processed: batch.count, batch }
const button = (w: ReturnType<typeof mount>, key: string) => w.findAll('button').find(el => el.text().includes(key))!

describe('dedicated line usage publication', () => {
  beforeEach(() => {
    vi.resetAllMocks()
    api.get.mockResolvedValue({ data: [] })
  })

  it.each(['quota', 'runpay'])('previews all pages, checks ownership and submits an enabled %s line exactly once', async billing_mode => {
    let dates: string[] = []
    api.get.mockImplementation(async (url: string) => {
      if (url.endsWith('/usage/dates')) return { data: dates }
      if (url.endsWith('/bills')) return { data: { items: [], total: 0, page: 1, page_size: 20 } }
      return { data: [{ ...config, id: 4, name: 'First' }, { ...config, billing_mode, settlement_cycle: 'daily' }] }
    })
    api.post.mockResolvedValueOnce({ data: preview }).mockResolvedValueOnce({ data: done })
    const w = mount(DedicatedLineModal, { props: { user }, global })
    await flushPromises()
    const openImport = () => w.findAll('article')[1].findAll('button').find(el => el.text().includes('usage.importTitle'))!.trigger('click')
    await openImport()
    await flushPromises()
    expect(api.get).toHaveBeenCalledWith('/admin/dedicated-lines/users/19/usage/dates', {
      params: { line_id: 5, revision: 2 }, signal: expect.any(AbortSignal)
    })
    expect(w.text()).toContain('usage.empty')
    const input = w.get('input[type=file]')
    const file = new File(['example'], 'usage-logs-20261211-20261217.csv')
    Object.defineProperty(input.element, 'files', { value: [file] })
    await input.trigger('change')
    expect(api.post).not.toHaveBeenCalled()
    await button(w, 'usage.preview').trigger('click')
    await flushPromises()
    const [url, form] = api.post.mock.calls[0]
    expect(url).toBe('/admin/dedicated-lines/users/19/usage/preview')
    expect(form.get('start')).toBe(batch.start)
    expect(form.get('end')).toBe(batch.end)
    expect(form.get('revision')).toBe('2')
    expect(form.get('line_id')).toBe('5')
    expect(form.has('preview_token')).toBe(false)
    expect(w.text()).toContain('demo-token')
    expect(w.text()).toContain(user.email)
    expect(w.text()).not.toContain('SECRET_FEE')
    expect(w.findAll('tbody tr')).toHaveLength(20)
    w.getComponent(Pagination).vm.$emit('update:page', 2)
    await flushPromises()
    expect(w.text()).toContain('model-20')
    expect(button(w, 'usage.publish').attributes('disabled')).toBeDefined()
    await w.get('input[type=checkbox]').setValue(true)
    const publish = button(w, 'usage.publish')
    await Promise.all([publish.trigger('click'), publish.trigger('click')])
    await flushPromises()
    expect(api.post).toHaveBeenCalledTimes(2)
    expect(api.post.mock.calls[1][0]).toBe('/admin/dedicated-lines/users/19/usage/import')
    expect(api.post.mock.calls[1][1].has('file')).toBe(false)
    expect(api.post.mock.calls[1][1].get('preview_token')).toBe('receipt')
    expect(api.showSuccess).toHaveBeenCalledOnce()
    expect(w.findComponent(DedicatedLineUsageImport).exists()).toBe(false)
    dates = ['2026-12-17 00:01:02 – 12:04:05', '2026-12-12 23:59:59']
    await openImport()
    await flushPromises()
    expect(w.findAll('section li').map(el => el.text())).toEqual(dates)
    expect(w.text()).not.toContain('demo-token')
    expect(w.find('table').exists()).toBe(false)
    w.unmount()
  })

  it('discards stale dates on line changes and distinguishes a failed refresh from empty history', async () => {
    let finish!: (result: { data: string[] }) => void
    const first = '2026-12-15 09:08:07'
    const latest = '2026-12-16 00:00:00 – 23:59:59'
    api.get.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
      .mockResolvedValueOnce({ data: [first] })
      .mockRejectedValueOnce(new Error('unavailable'))
      .mockResolvedValueOnce({ data: [latest, first] })
    const w = mount(DedicatedLineUsageImport, { props: { user, config }, global })
    const signal = api.get.mock.calls[0][1].signal
    await w.setProps({ config: { ...config, id: 6 } })
    expect(signal.aborted).toBe(true)
    finish({ data: ['2026-12-01 10:00:00'] })
    await flushPromises()
    expect(w.findAll('section li').map(el => el.text())).toEqual([first])
    await button(w, 'common.refresh').trigger('click')
    await flushPromises()
    expect(w.get('[role=alert]').text()).toContain('unavailable')
    expect(w.text()).not.toContain('usage.empty')
    expect(w.find('section li').exists()).toBe(false)
    await button(w, 'common.refresh').trigger('click')
    await flushPromises()
    expect(w.findAll('section li').map(el => el.text())).toEqual([latest, first])
    expect(w.find('[role=alert]').exists()).toBe(false)
    w.unmount()
  })

  it('shows only new charges grouped by consumption date, then publishes on confirmation', async () => {
    const billing_periods = [15, 16].map(day => ({
      period_start: `2026-12-${day}T00:00:00+08:00`, period_end: `2026-12-${day + 1}T00:00:00+08:00`,
      usage_count: 2, amount: '0.14', model_items: [{ model: 'image-A', count: 2, sale_price: '0.07', cost_price: 'SECRET_COST', amount: '0.14' }]
    }))
    api.post.mockResolvedValueOnce({ data: { ...preview, billing_periods } }).mockResolvedValueOnce({ data: done })
    const w = mount(DedicatedLineUsageImport, {
      props: { user, config: { ...config, billing_mode: 'runpay', settlement_method: 'records', settlement_cycle: 'daily' } }, global
    })
    const input = w.get('input[type=file]')
    Object.defineProperty(input.element, 'files', { value: [new File(['example'], 'usage-logs-20261211-20261217.csv')] })
    await input.trigger('change')
    await button(w, 'usage.preview').trigger('click')
    await flushPromises()
    expect(w.text()).toContain('2026/12/15 00:00 – 2026/12/15 23:59')
    expect(w.text()).toContain('2026/12/16 00:00 – 2026/12/16 23:59')
    expect(w.text()).toContain('image-A')
    expect(w.text()).toContain('{"count":2} × $0.07 = $0.14')
    expect(w.text()).not.toContain('SECRET_COST')
    expect(button(w, 'models.publish').attributes('disabled')).toBeDefined()
    await w.get('input[type=checkbox]').setValue(true)
    await button(w, 'models.publish').trigger('click')
    await flushPromises()
    expect(api.post.mock.calls[1][1].get('preview_token')).toBe('receipt')
    expect(w.emitted('published')).toHaveLength(1)
    w.unmount()
  })

  it('sends ordered slices once and displays the full range and count separately from sample pages', async () => {
    const size = 300 * 1024 * 1024 + 11
    const file = new File(['small fixture'], 'usage-logs-20261211-20261217.csv')
    Object.defineProperty(file, 'size', { value: size })
    const slice = vi.spyOn(file, 'slice').mockImplementation(() => new Blob(['chunk']))
    const sample = { ...preview, count: 1_000_000, actual_start: '2026-12-11 02:03:04' }
    api.post.mockImplementation(async (_, form: FormData) => ({
      data: Number(form.get('offset')) === size - 11 ? sample : { upload_id: 'upload' }
    }))
    const w = mount(DedicatedLineUsageImport, { props: { user, config }, global })
    const input = w.get('input[type=file]')
    Object.defineProperty(input.element, 'files', { value: [file] })
    await input.trigger('change')
    await button(w, 'usage.preview').trigger('click')
    await flushPromises()
    expect(slice).toHaveBeenCalledTimes(76)
    expect(slice.mock.calls[75]).toEqual([size - 11, size])
    expect(api.post.mock.calls[1][1].get('upload_id')).toBe('upload')
    expect(api.post.mock.calls[1][1].get('offset')).toBe(String(4 * 1024 * 1024))
    expect(api.post.mock.calls[1][1].get('total_bytes')).toBe(String(size))
    expect(w.text()).toContain(sample.actual_start)
    expect(w.text()).toContain(sample.count.toLocaleString())
    expect(w.text()).toContain('usage.sample')
    expect(w.getComponent(Pagination).props('total')).toBe(21)
    w.unmount()
    expect(api.delete).toHaveBeenCalledWith('/admin/dedicated-lines/users/19/usage/preview/upload')
  })

  it('polls the confirmed job without reposting the CSV or the confirmation', async () => {
    vi.useFakeTimers()
    try {
      api.post.mockResolvedValueOnce({ data: { state: 'queued', upload_id: 'upload', processed: 0 } })
      api.get.mockResolvedValueOnce({ data: { state: 'writing', upload_id: 'upload', processed: 12 } })
        .mockResolvedValueOnce({ data: done })
      const progress = vi.fn()
      const pending = lineUsageAPI.publish(19, { ...batch, revision: 2, file: new File(['csv'], 'a.csv') }, preview, progress)
      await vi.advanceTimersByTimeAsync(3500)
      expect(await pending).toEqual(batch)
      expect(progress).toHaveBeenCalledWith(expect.objectContaining({ processed: 12 }))
      expect(api.post).toHaveBeenCalledTimes(1)
      expect(api.post.mock.calls[0][1].has('file')).toBe(false)
      expect(api.get).toHaveBeenCalledWith('/admin/dedicated-lines/users/19/usage/import/upload')
    } finally {
      vi.useRealTimers()
    }
  })

  it('waits out a rate limit and checks a lost confirmation without billing twice', async () => {
    vi.useFakeTimers()
    try {
      const data = { ...batch, revision: 2, file: new File(['csv'], 'a.csv') }
      api.post.mockRejectedValueOnce({ status: 429, retry_after_seconds: 3 })
        .mockResolvedValueOnce({ data: preview }).mockRejectedValueOnce({ status: 0 })
      api.get.mockResolvedValueOnce({ data: done })
      const result = lineUsageAPI.preview(19, data, vi.fn(), new AbortController().signal)
      await vi.advanceTimersByTimeAsync(2999)
      expect(api.post).toHaveBeenCalledTimes(1)
      await vi.advanceTimersByTimeAsync(1)
      const receipt = await result
      expect(await lineUsageAPI.publish(19, data, receipt, vi.fn())).toEqual(batch)
      expect(api.post).toHaveBeenCalledTimes(3)
      expect(api.get).toHaveBeenCalledWith('/admin/dedicated-lines/users/19/usage/import/upload')
    } finally {
      vi.useRealTimers()
    }
  })

  it('invalidates a preview after period or file changes and shows validation errors', async () => {
    api.post.mockResolvedValue({ data: preview })
    const w = mount(DedicatedLineUsageImport, { props: { user, config }, global })
    const input = w.get('input[type=file]')
    const setFile = async (name: string) => {
      Object.defineProperty(input.element, 'files', { configurable: true, value: [new File(['example'], name)] })
      await input.trigger('change')
    }
    await setFile('usage-logs-20261211-20261217.csv')
    await button(w, 'usage.preview').trigger('click')
    await flushPromises()
    await w.get('input[type=checkbox]').setValue(true)
    await w.get('input[type=datetime-local]').setValue('2026-12-12T00:00')
    expect(w.find('table').exists()).toBe(false)
    await button(w, 'usage.preview').trigger('click')
    await flushPromises()
    expect(button(w, 'usage.publish').attributes('disabled')).toBeDefined()
    await setFile('other.csv')
    expect(w.find('table').exists()).toBe(false)
    api.post.mockRejectedValueOnce(new Error('mixed tokens'))
    await button(w, 'usage.preview').trigger('click')
    await flushPromises()
    expect(w.get('[role=alert]').text()).toContain('mixed tokens')
    await setFile('file.xlsx')
    expect(button(w, 'usage.preview').attributes('disabled')).toBeDefined()
    w.unmount()
  })

  it('shows only published batches, changes pages and periods and never renders cost fields', async () => {
    api.get.mockImplementation(async (url: string, options?: { params: { page: number } }) => {
      switch (url) {
        case '/user/dedicated-line':
          return { data: [{ ...config, balance: '0' }] }
        case '/user/dedicated-line/billing-summary':
          return { data: { has_runpay: false, unpaid_periods: 0, by_line: {} } }
        case '/user/dedicated-line/usage':
          return { data: [batch, { ...batch, id: 4, token_name: 'other', count: 1 }] }
        case '/user/dedicated-line/usage/5':
          return options?.params.page === 2
            ? { data: { page: 2, items: [{ ...row, model: 'page-two' }] } }
            : { data: { page: 1, items: [row] } }
        case '/user/dedicated-line/usage/4':
          return { data: { page: 1, items: [{ ...row, model: 'other-batch' }] } }
        default:
          throw new Error('Unexpected request ' + url)
      }
    })
    const w = mount(DedicatedLineCard, { global })
    await flushPromises()
    await button(w, 'usage.history').trigger('click')
    await flushPromises()
    expect(api.get).toHaveBeenCalledWith('/user/dedicated-line/usage')
    expect(w.text()).toContain(batch.start)
    expect(w.text()).toContain('demo-model')
    expect(w.text()).not.toContain('SECRET_FEE')
    await button(w, 'usage.more').trigger('click')
    expect(w.text()).toContain('request-1')
    expect(w.text()).toContain('192.0.2.1')
    w.getComponent(Pagination).vm.$emit('update:page', 2)
    await flushPromises()
    expect(api.get).toHaveBeenLastCalledWith('/user/dedicated-line/usage/5', { params: { page: 2, page_size: 20 } })
    expect(w.text()).toContain('page-two')
    await w.get('select').setValue('4')
    await flushPromises()
    expect(api.get).toHaveBeenLastCalledWith('/user/dedicated-line/usage/4', { params: { page: 1, page_size: 20 } })
    expect(w.text()).toContain('other-batch')
    expect(w.text()).not.toContain('page-two')
    w.unmount()
  })

  it('opens the selected runpay key’s own published records even when masked tails match', async () => {
    const first = { id: 5, revision: 2, name: 'First', billing_mode: 'runpay', settlement_cycle: 'daily', sale_price: '2', key_tail: '4321' }
    const second = { ...first, id: 6, name: 'Second', settlement_cycle: 'weekly' }
    api.get.mockImplementation(async (url: string) => {
      switch (url) {
        case '/user/dedicated-line':
          return { data: [first, second] }
        case '/user/dedicated-line/billing-summary':
          return { data: { has_runpay: true, unpaid_periods: 3, by_line: {
            5: { revision: 2, unpaid_periods: 2 }, 6: { revision: 2, unpaid_periods: 1 }
          } } }
        case '/user/dedicated-line/usage':
          return { data: [{ ...batch, line_name: 'First' }, { ...batch, id: 98, line_id: 6, line_name: 'Second' }] }
        case '/user/dedicated-line/usage/5':
          return { data: { page: 1, items: [{ ...row, model: 'first-model' }] } }
        case '/user/dedicated-line/usage/98':
          return { data: { page: 1, items: [{ ...row, model: 'second-model' }] } }
        default:
          throw new Error('Unexpected request ' + url)
      }
    })
    const w = mount(DedicatedLineCard, { global })
    await flushPromises()
    const cards = w.findAll('section')
    expect(cards).toHaveLength(2)
    for (const index of [1, 0]) {
      await cards[index].findAll('button').find(el => el.text().includes('usage.history'))!.trigger('click')
      await flushPromises()
      const history = w.getComponent(DedicatedLineUsageHistory)
      expect(history.findAll('option')).toHaveLength(1)
      expect(history.text()).toContain(index ? 'Second · Key ••••4321' : 'First · Key ••••4321')
      expect(history.text()).toContain(index ? 'second-model' : 'first-model')
      expect(history.text()).not.toContain(index ? 'first-model' : 'second-model')
      expect(history.text()).not.toContain('SECRET_FEE')
      history.vm.$emit('close')
      await flushPromises()
    }
    w.unmount()
  })

  it('handles unpublished records and a failed refresh without exposing stale rows', async () => {
    api.get.mockResolvedValueOnce({ data: [] }).mockRejectedValueOnce(new Error('unavailable'))
    const w = mount(DedicatedLineUsageHistory, { props: { line: { ...config, balance: '0', failed: false } }, global })
    await flushPromises()
    expect(w.text()).toContain('usage.emptyHint')
    await button(w, 'common.refresh').trigger('click')
    await flushPromises()
    expect(w.get('[role=alert]').text()).toContain('dedicatedLine.loadFailed')
    expect(w.find('table').exists()).toBe(false)
    w.unmount()
  })

  it('only shows batches belonging to the selected line', async () => {
    api.get.mockResolvedValueOnce({ data: [
      { ...batch, id: 99, line_id: 6, line_name: 'Other line' }, batch
    ] }).mockResolvedValueOnce({ data: { page: 1, items: [row] } })
    const w = mount(DedicatedLineUsageHistory, { props: { line: { ...config, balance: '0', failed: false, sale_price: '2' } }, global })
    await flushPromises()
    expect(w.findAll('option')).toHaveLength(1)
    expect(w.text()).not.toContain('Other line')
    expect(api.get).toHaveBeenLastCalledWith('/user/dedicated-line/usage/5', { params: { page: 1, page_size: 20 } })
    w.unmount()
  })
})
