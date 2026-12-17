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

describe('dedicated line management', () => {
  beforeEach(() => { vi.resetAllMocks() })

  it('tests the config before enabling and drops the preview when a price changes', async () => {
    api.get.mockResolvedValue({ data: { revision: 8, enabled: true, name: 'A', model: 'Legacy model value', endpoint: 'https://example.test', key_tail: 'abcd', cost_price: '2', sale_price: '3' } })
    api.post.mockResolvedValue({ data: { remaining: '15', cost_remaining: '10', key_tail: 'abcd' } })
    const w = mount(DedicatedLineModal, { props: { user: { id: 4, email: 'user@example.test' } as AdminUser }, global })
    await flushPromises()
    expect(w.findAll('input')).toHaveLength(5)
    expect(w.text()).not.toContain('dedicatedLine.model')
    expect(w.get('.btn-primary').attributes('disabled')).toBeDefined()
    expect((w.get('input[type="password"]').element as HTMLInputElement).value).toBe('')
    await w.findAll('button').find(button => button.text().includes('dedicatedLine.test'))!.trigger('click')
    await flushPromises()
    expect(api.post.mock.calls[0][0]).toBe('/admin/dedicated-lines/users/4/test')
    expect(api.post.mock.calls[0][1]).not.toHaveProperty('model')
    expect(w.text()).toContain('$15.00')
    expect(w.get('.btn-primary').attributes('disabled')).toBeUndefined()
    await w.findAll('input')[4].setValue('4')
    expect(w.get('.btn-primary').attributes('disabled')).toBeDefined()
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
