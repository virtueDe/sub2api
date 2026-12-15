import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import DedicatedLineModal from '../DedicatedLineModal.vue'
import DedicatedLineTransfers from '../DedicatedLineTransfers.vue'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import type { AdminUser } from '@/types'

const api = vi.hoisted(() => ({ get: vi.fn(), post: vi.fn(), put: vi.fn(), showSuccess: vi.fn(), showError: vi.fn() }))
vi.mock('@/api/client', () => ({ apiClient: api }))
vi.mock('@/utils/format', () => ({ formatDateTime: (s: string) => s }))
vi.mock('@/stores/app', () => ({ useAppStore: () => api }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string, params?: object) => key + JSON.stringify(params ?? {}) }) }))
const global = { stubs: { BaseDialog: { template: '<div><slot/><slot name="footer"/></div>' }, ConfirmDialog: true } }

describe('dedicated line management', () => {
  beforeEach(() => { vi.resetAllMocks() })

  it('tests the config before enabling and drops the preview when a price changes', async () => {
    api.get.mockResolvedValue({ data: { revision: 8, enabled: true, name: 'A', model: 'M', endpoint: 'https://example.test', key_tail: 'abcd', cost_price: '2', sale_price: '3' } })
    api.post.mockResolvedValue({ data: { remaining: '15', cost_remaining: '10', key_tail: 'abcd' } })
    const w = mount(DedicatedLineModal, { props: { user: { id: 4, email: 'user@example.test' } as AdminUser }, global })
    await flushPromises()
    expect(w.get('.btn-primary').attributes('disabled')).toBeDefined()
    expect((w.get('input[type="password"]').element as HTMLInputElement).value).toBe('')
    await w.findAll('button')[1].trigger('click')
    await flushPromises()
    expect(w.text()).toContain('$15.00')
    expect(w.get('.btn-primary').attributes('disabled')).toBeUndefined()
    await w.findAll('input')[5].setValue('4')
    expect(w.get('.btn-primary').attributes('disabled')).toBeDefined()
    expect(w.text()).not.toContain('$15.00')
    w.unmount()
  })

  it.each(['complete', 'return'])('requires confirmation before %s', async action => {
    api.get.mockResolvedValueOnce({ data: [{ id: 51, email: 'user@example.test', amount: '3', cost_units: '1000000', created_at: '2026-12-01T00:00:00Z' }] }).mockResolvedValue({ data: [] })
    api.post.mockResolvedValue({ data: null })
    const w = mount(DedicatedLineTransfers, { global })
    await flushPromises()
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
