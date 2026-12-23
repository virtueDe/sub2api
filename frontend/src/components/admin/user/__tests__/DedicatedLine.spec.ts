import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import DedicatedLineModal from '../DedicatedLineModal.vue'
import DedicatedLineTransfers from '../DedicatedLineTransfers.vue'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import type { AdminUser } from '@/types'
import { lineCreditUSD, lineUnits } from '@/api/dedicatedLine'

const api = vi.hoisted(() => ({ get: vi.fn(), post: vi.fn(), put: vi.fn(), showSuccess: vi.fn(), showError: vi.fn() }))
vi.mock('@/api/client', () => ({ apiClient: api }))
vi.mock('@/utils/format', () => ({ formatDateTime: (s: string) => s }))
vi.mock('@/stores/app', () => ({ useAppStore: () => api }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string, params?: object) => key + JSON.stringify(params ?? {}) }) }))
const global = { stubs: { BaseDialog: { template: '<div><slot/><slot name="footer"/></div>' }, ConfirmDialog: true } }

function mockAdminReads(config: unknown[] = [], billItems: unknown[] = []) {
  api.get.mockImplementation((url: string) => Promise.resolve({
    data: String(url).endsWith('/bills')
      ? { items: billItems, total: billItems.length, page: 1, page_size: 20 }
      : String(url).endsWith('/transfers') ? [] : config
  }))
}

describe('dedicated line management', () => {
  beforeEach(() => { vi.resetAllMocks(); mockAdminReads() })

  it('tests the config before enabling and drops the preview when a price changes', async () => {
    mockAdminReads([{ id: 9, revision: 8, enabled: true, name: 'A', model: 'Legacy model value', endpoint: 'https://example.test', key_tail: 'abcd', cost_price: '2', sale_price: '3', billing_mode: 'quota', settlement_cycle: 'daily' }])
    api.post.mockResolvedValue({ data: { remaining: '15', cost_remaining: '10', key_tail: 'abcd' } })
    const w = mount(DedicatedLineModal, { props: { user: { id: 4, email: 'user@example.test' } as AdminUser }, global })
    await flushPromises()
    expect(w.findAll('input')).toHaveLength(0)
    expect(w.text()).toContain('A')
    await w.findAll('button').find(button => button.text().includes('common.edit'))!.trigger('click')
    expect(w.findAll('input')).toHaveLength(5)
    expect(w.get('.btn-primary').attributes('disabled')).toBeDefined()
    expect((w.get('input[type="password"]').element as HTMLInputElement).value).toBe('')
    await w.findAll('button').find(button => button.text().includes('dedicatedLine.test'))!.trigger('click')
    await flushPromises()
    expect(api.post.mock.calls[0][0]).toBe('/admin/dedicated-lines/users/4/test')
    expect(api.post.mock.calls[0][1]).not.toHaveProperty('model')
    expect(api.post.mock.calls[0][1]).toHaveProperty('line_id', 9)
    expect(w.text()).toContain('$15.00')
    expect(w.get('.btn-primary').attributes('disabled')).toBeUndefined()
    expect(w.text()).toContain('usage.importTitle')
    await w.findAll('input')[4].setValue('4')
    expect(w.get('.btn-primary').attributes('disabled')).toBeDefined()
    expect(w.text()).not.toContain('usage.importTitle')
    expect(w.text()).toContain('models.saveBeforeImport')
    expect(w.text()).not.toContain('$15.00')
    w.unmount()
  })

  it.each(['complete', 'return'])('requires confirmation before %s', async action => {
    api.get.mockResolvedValueOnce({ data: [{ id: 51, email: 'user@example.test', amount: '3', cost_units: '1000000', created_at: '2026-12-01T00:00:00Z' }] }).mockResolvedValue({ data: [] })
    api.post.mockResolvedValue({ data: null })
    const w = mount(DedicatedLineTransfers, { global })
    await flushPromises()
    if (action === 'complete') {
      expect(w.text()).toContain('$2.00 USD')
      expect(w.text()).toContain('1,000,000')
    }
    await w.get(action === 'complete' ? 'article .btn-primary' : 'article .btn-secondary').trigger('click')
    expect(api.post).not.toHaveBeenCalled()
    w.getComponent(ConfirmDialog).vm.$emit('confirm')
    await flushPromises()
    expect(api.post).toHaveBeenCalledWith('/admin/dedicated-lines/transfers/51', { action })
    expect(w.emitted('changed')).toHaveLength(1)
    expect(w.find('article').exists()).toBe(false)
    w.unmount()
  })

  it('adds another binding without reusing an existing line ID or revision', async () => {
    mockAdminReads([{ id: 9, revision: 8, enabled: true, name: 'A', endpoint: 'https://example.test', key_tail: 'abcd', cost_price: '2', sale_price: '3', billing_mode: 'quota', settlement_cycle: 'daily' }])
    api.post.mockResolvedValue({ data: { remaining: '15', cost_remaining: '10', key_tail: 'efgh' } })
    api.put.mockResolvedValue({ data: null })
    const w = mount(DedicatedLineModal, { props: { user: { id: 4, email: 'user@example.test' } as AdminUser }, global })
    await flushPromises()
    await w.get('.btn-primary').trigger('click')
    const values = ['B', 'https://second.example.test', 'second-key-efgh', '1', '2']
    for (const [i, input] of w.findAll('input').entries()) await input.setValue(values[i])
    await w.findAll('button').find(button => button.text().includes('dedicatedLine.test'))!.trigger('click')
    await flushPromises()
    await w.get('.btn-primary').trigger('click')
    await flushPromises()
    expect(api.put).toHaveBeenCalledWith('/admin/dedicated-lines/users/4', {
      line_id: 0, revision: 0, name: 'B', endpoint: 'https://second.example.test', key: 'second-key-efgh', cost_price: '1', sale_price: '2', billing_mode: 'quota', settlement_cycle: 'daily', settlement_method: 'quota', model_prices: []
    })
    expect(w.emitted('close')).toHaveLength(1)
    w.unmount()
  })

  it('fetches per-key models, keeps manual prices on refresh and saves record billing', async () => {
    api.post.mockResolvedValueOnce({ data: ['image-A'] }).mockResolvedValueOnce({ data: ['image-A', 'image-B'] })
      .mockResolvedValueOnce({ data: { key_tail: '4321' } })
    api.put.mockResolvedValue({ data: null })
    const w = mount(DedicatedLineModal, { props: { user: { id: 4, email: 'user@example.test' } as AdminUser }, global })
    const click = (key: string) => w.findAll('button').find(b => b.text().includes(key))!.trigger('click')
    await flushPromises()
    await w.get('.btn-primary').trigger('click')
    const values = ['Line', 'https://example.test/v1', 'test-key-4321', '1', '2']
    for (const [i, input] of w.findAll('input').entries()) await input.setValue(values[i])
    await w.get('input[type=password]').trigger('blur')
    await flushPromises()
    expect(api.post).toHaveBeenCalledWith('/admin/dedicated-lines/users/4/models', {
      line_id: 0, revision: 0, endpoint: values[1], key: values[2]
    })
    await w.findAll('select')[0].setValue('runpay')
    await w.findAll('select')[1].setValue('weekly')
    await w.findAll('select')[2].setValue('records')
    await w.get('input[aria-label^="dedicatedLine.cost"]').setValue('0.01')
    await w.get('input[aria-label^="dedicatedLine.sale"]').setValue('0.07')
    await click('models.sync')
    await flushPromises()
    await click('models.fill')
    await click('dedicatedLine.test')
    await flushPromises()
    await w.get('.btn-primary').trigger('click')
    await flushPromises()
    expect(api.put).toHaveBeenCalledWith('/admin/dedicated-lines/users/4', expect.objectContaining({
      billing_mode: 'runpay', settlement_cycle: 'weekly', settlement_method: 'records',
      model_prices: [{ model: 'image-A', cost_price: '0.01', sale_price: '0.07' }, { model: 'image-B', cost_price: '1', sale_price: '2' }]
    }))
    w.unmount()
  })

  it('discards the old model response when replacing a key', async () => {
    let finish!: (v: unknown) => void
    api.post.mockImplementationOnce(() => new Promise(resolve => { finish = resolve })).mockResolvedValueOnce({ data: ['new'] })
    const w = mount(DedicatedLineModal, { props: { user: { id: 4 } as AdminUser }, global })
    await flushPromises()
    await w.get('.btn-primary').trigger('click')
    await w.get('input[type=url]').setValue('https://example.test')
    const input = w.get('input[type=password]')
    for (const key of ['first-key', 'second-key']) {
      await input.setValue(key)
      await input.trigger('blur')
    }
    finish({ data: ['old'] })
    await flushPromises()
    const models = w.findAll<HTMLInputElement>('input[aria-label^="dedicatedLine.models.model"]')
    expect(models.map(el => el.element.value)).toEqual(['new'])
    w.unmount()
  })

  it('sends the selected runpay cycle when adding a runpay key', async () => {
    mockAdminReads([])
    api.post.mockResolvedValue({ data: { remaining: '15', cost_remaining: '10', key_tail: 'efgh' } })
    api.put.mockResolvedValue({ data: null })
    const w = mount(DedicatedLineModal, { props: { user: { id: 4, email: 'user@example.test' } as AdminUser }, global })
    await flushPromises()
    await w.get('.btn-primary').trigger('click')
    const values = ['B', 'https://second.example.test', 'second-key-efgh', '1', '2']
    for (const [i, input] of w.findAll('input').entries()) await input.setValue(values[i])
    await w.findAll('select')[0].setValue('runpay')
    await w.findAll('select')[1].setValue('weekly')
    await w.findAll('button').find(button => button.text().includes('dedicatedLine.test'))!.trigger('click')
    await flushPromises()
    expect(api.post).toHaveBeenCalledWith('/admin/dedicated-lines/users/4/test', expect.objectContaining({
      billing_mode: 'runpay', settlement_cycle: 'weekly'
    }))
    await w.get('.btn-primary').trigger('click')
    await flushPromises()
    expect(api.put).toHaveBeenCalledWith('/admin/dedicated-lines/users/4', expect.objectContaining({
      billing_mode: 'runpay', settlement_cycle: 'weekly'
    }))
    w.unmount()
  })

  it.each(['save', 'disable'])('targets the second binding when performing %s', async action => {
    const first = { id: 9, revision: 8, enabled: true, name: 'A', endpoint: 'https://example.test', key_tail: 'abcd', cost_price: '2', sale_price: '3' }
    const second = { ...first, id: 10, revision: 3, name: 'B', pending: false }
    mockAdminReads([{ ...first, pending: true, billing_mode: 'quota', settlement_cycle: 'daily' }, { ...second, billing_mode: 'quota', settlement_cycle: 'daily' }])
    api.post.mockResolvedValue({ data: { remaining: '15', cost_remaining: '10', key_tail: 'abcd' } })
    api.put.mockResolvedValue({ data: null })
    const w = mount(DedicatedLineModal, { props: { user: { id: 4, email: 'user@example.test' } as AdminUser }, global })
    await flushPromises()
    await w.findAll('article')[1].findAll('button').find(button => button.text().includes('common.edit'))!.trigger('click')
    expect(w.get('fieldset').attributes('disabled')).toBeUndefined()
    if (action === 'disable') {
      await w.findAll('button').find(button => button.text().includes('dedicatedLine.disable'))!.trigger('click')
      await flushPromises()
      expect(api.post).toHaveBeenCalledWith('/admin/dedicated-lines/users/4/disable', { line_id: 10, revision: 3 })
    } else {
      await w.findAll('input')[0].setValue('Edited B')
      await w.findAll('button').find(button => button.text().includes('dedicatedLine.test'))!.trigger('click')
      await flushPromises()
      await w.get('.btn-primary').trigger('click')
      await flushPromises()
      expect(api.put).toHaveBeenCalledWith('/admin/dedicated-lines/users/4', expect.objectContaining({ line_id: 10, revision: 3, name: 'Edited B', key: '' }))
    }
    w.unmount()
  })

  it('sends the reviewed usage count when settling a records bill', async () => {
    mockAdminReads([], [{
      id: 91, status: 'unpaid', settlement_method: 'records', period_start: '2026-12-21T00:00:00+08:00', period_end: '2026-12-22T00:00:00+08:00',
      amount: '0.21', usage_count: 3, model_items: [{ model: 'image-A', count: 3, sale_price: '0.07', amount: '0.21' }]
    }])
    const w = mount(DedicatedLineModal, { props: { user: { id: 4 } as AdminUser }, global })
    await flushPromises()
    expect(w.get('details').text()).toContain('image-A')
    await w.get('button.btn-primary.btn-xs').trigger('click')
    w.getComponent(ConfirmDialog).vm.$emit('confirm')
    await flushPromises()
    expect(api.post).toHaveBeenCalledWith('/admin/dedicated-lines/users/4/bills/91/settle?usage_count=3')
    w.unmount()
  })

  it('allows a runpay key to choose its settlement cycle and settles bills by period', async () => {
    const bill = { id: 91, line_id: 9, line_name: 'Runpay A', key_tail: 'abcd', settlement_cycle: 'weekly', period_start: '2026-12-21T00:00:00+08:00', period_end: '2026-12-28T00:00:00+08:00', used_units: 500000, cost_price: '2', sale_price: '3', amount: '1.5', status: 'unpaid', review_required: false, generated_at: '2026-12-28T00:00:00Z' }
    mockAdminReads([{ id: 9, revision: 1, enabled: true, name: 'Runpay A', endpoint: 'https://example.test', key_tail: 'abcd', cost_price: '2', sale_price: '3', billing_mode: 'runpay', settlement_cycle: 'weekly' }], [bill])
    api.post.mockResolvedValue({ data: null })
    const w = mount(DedicatedLineModal, { props: { user: { id: 4, email: 'user@example.test' } as AdminUser }, global })
    await flushPromises()
    expect(w.text()).toContain('dedicatedLine.weekly')
    expect(w.text()).toContain('$1.50')
    expect(w.text()).toContain('12/27 23:59')
    expect(w.text()).not.toContain('12/28 00:00')
    await w.get('button.btn-primary.btn-xs').trigger('click')
    expect(api.post).not.toHaveBeenCalled()
    w.getComponent(ConfirmDialog).vm.$emit('confirm')
    await flushPromises()
    expect(api.post).toHaveBeenCalledWith('/admin/dedicated-lines/users/4/bills/91/settle')
    w.unmount()
  })
})

describe('dedicated line quota credit display', () => {
  it.each([
    ['500000', '$1.00'],
    ['1000000', '$2.00'],
    ['98214286', '$196.43'],
    ['1250', '$0.00'],
    ['2500', '$0.01']
  ])('converts %s raw units to %s', (units, expected) => {
    expect(lineCreditUSD(units)).toBe(expected)
  })

  it('formats raw units without converting them to a number', () => {
    expect(lineUnits('98214286')).toBe('98,214,286')
  })
})
