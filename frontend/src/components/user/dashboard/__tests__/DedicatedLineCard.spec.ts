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
  id: 12, name: 'Example', key_tail: 'ABCD', revision: 7, balance: '5.12345678', sale_price: '3', estimated_count: '45', failed: false,
  quota: { total: '15', remaining: '11.4', used: '3.6', unlimited: false }
}

describe('dedicated line dashboard', () => {
  beforeEach(() => { vi.resetAllMocks() })

  it('does not render an entry without an enabled binding', async () => {
    api.get.mockResolvedValue({ data: [] })
    const w = shallowMount(DedicatedLineCard)
    await flushPromises()
    expect(w.find('section').exists()).toBe(false)
    expect(api.get).toHaveBeenCalledWith('/user/dedicated-line')
    w.unmount()
  })

  it('confirms the exact available amount and blocks repeat applications', async () => {
    api.get.mockResolvedValueOnce({ data: [line] }).mockResolvedValue({
      data: [{ ...line, balance: '0', latest: { status: 'pending', amount: line.balance } }]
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
    api.get.mockRejectedValueOnce(new Error('temporary')).mockResolvedValueOnce({ data: [line] })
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
    api.get.mockResolvedValueOnce({ data: [line, second] }).mockResolvedValue({ data: [line, { ...second, latest: { status: 'pending', amount: line.balance } }] })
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
    api.get.mockResolvedValue({ data: [
      { ...line, quota: { ...line.quota, unlimited: true }, estimated_count: undefined },
      { ...line, id: 13, quota: undefined, estimated_count: undefined }
    ] })
    const w = shallowMount(DedicatedLineCard)
    await flushPromises()
    expect(w.findAll('section')[0].text()).toContain('dedicatedLine.unlimited')
    expect(w.findAll('section')[1].text()).toContain('dedicatedLine.estimatedUnavailable')
    w.unmount()
  })

  it('labels stale results and hides the card after deactivation', async () => {
    api.get.mockResolvedValueOnce({ data: [{ ...line, failed: true }] }).mockResolvedValueOnce({ data: [] })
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
