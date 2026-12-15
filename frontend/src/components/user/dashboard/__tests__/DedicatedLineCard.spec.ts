import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, shallowMount } from '@vue/test-utils'
import DedicatedLineCard from '../DedicatedLineCard.vue'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'

const api = vi.hoisted(() => ({ get: vi.fn(), post: vi.fn(), refreshUser: vi.fn(), showSuccess: vi.fn(), showError: vi.fn() }))
vi.mock('@/api/client', () => ({ apiClient: api }))
vi.mock('@/utils/format', () => ({ formatDateTime: (s: string) => s }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => api }))
vi.mock('@/stores/app', () => ({ useAppStore: () => api }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string, params?: object) => key + JSON.stringify(params ?? {}) }) }))

const line = {
  name: 'Example', key_tail: 'ABCD', revision: 7, balance: '5.12345678', failed: false,
  quota: { total: '15', remaining: '11.4', used: '3.6', unlimited: false }
}

describe('dedicated line dashboard', () => {
  beforeEach(() => { vi.resetAllMocks() })

  it('does not render an entry without an enabled binding', async () => {
    api.get.mockResolvedValue({ data: null })
    const w = shallowMount(DedicatedLineCard)
    await flushPromises()
    expect(w.find('section').exists()).toBe(false)
    expect(api.get).toHaveBeenCalledWith('/user/dedicated-line')
    w.unmount()
  })

  it('confirms the exact available amount and blocks repeat applications', async () => {
    api.get.mockResolvedValueOnce({ data: line }).mockResolvedValue({
      data: { ...line, balance: '0', latest: { status: 'pending', amount: line.balance } }
    })
    api.post.mockResolvedValue({ data: null })
    const w = shallowMount(DedicatedLineCard)
    await flushPromises()
    expect(w.text()).toContain('$11.40')
    expect(w.text()).toContain('24%')
    await w.get('.btn-primary').trigger('click')
    expect(api.post).not.toHaveBeenCalled()
    const confirm = w.getComponent(ConfirmDialog)
    expect(confirm.props('message')).toContain('$5.12345678')
    confirm.vm.$emit('confirm')
    confirm.vm.$emit('confirm')
    await flushPromises()
    expect(api.post).toHaveBeenCalledTimes(1)
    expect(api.post).toHaveBeenCalledWith('/user/dedicated-line/transfers', { revision: 7, balance: '5.12345678' })
    expect(api.refreshUser).toHaveBeenCalledOnce()
    expect(w.text()).toContain('dedicatedLine.pending')
    expect(w.get('.btn-primary').attributes('disabled')).toBeDefined()
    w.unmount()
  })

  it('offers a neutral retry when the first binding lookup fails', async () => {
    api.get.mockRejectedValueOnce(new Error('temporary')).mockResolvedValueOnce({ data: line })
    const w = shallowMount(DedicatedLineCard)
    await flushPromises()
    expect(w.find('section').exists()).toBe(false)
    expect(w.text()).toContain('dedicatedLine.dashboardError')
    await w.get('button').trigger('click')
    await flushPromises()
    expect(w.text()).toContain('$11.40')
    w.unmount()
  })

  it('labels stale results and hides the card after deactivation', async () => {
    api.get.mockResolvedValueOnce({ data: { ...line, failed: true } }).mockResolvedValueOnce({ data: null })
    const w = shallowMount(DedicatedLineCard)
    await flushPromises()
    expect(w.text()).toContain('dedicatedLine.stale')
    expect(w.text()).toContain('$11.40')
    await w.get('.btn-secondary').trigger('click')
    await flushPromises()
    expect(w.find('section').exists()).toBe(false)
    w.unmount()
  })
})
