import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import type { AdminUser } from '@/types'
import UserBalanceHistoryModal from '../UserBalanceHistoryModal.vue'

const mocks = vi.hoisted(() => ({ getUserBalanceHistory: vi.fn() }))
vi.mock('@/api/admin', () => ({ adminAPI: { users: mocks } }))
vi.mock('@/utils/format', () => ({ formatDateTime: () => 'date' }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({
  t: (key: string, params?: { line: string; id: number }) =>
    params ? `${params.line} · #${params.id}` : key
}) }))
enableAutoUnmount(afterEach)
beforeEach(() => { vi.clearAllMocks(); vi.spyOn(console, 'error').mockImplementation(() => {}) })
afterEach(() => vi.restoreAllMocks())
function result(id: number) {
  return { items: [{ id, type: 'admin_balance', value: id, notes: `History ${id}` }], total: 1, total_recharged: id }
}
function deferred() {
  let resolve!: (value: ReturnType<typeof result>) => void
  let reject!: (reason: unknown) => void
  const promise = new Promise<ReturnType<typeof result>>((res, rej) => { resolve = res; reject = rej })
  return { promise, resolve, reject }
}
async function openDialog() {
  const wrapper = mount(UserBalanceHistoryModal, {
    props: { show: false, user: { id: 1, email: 'one@example.com', balance: 1 } as AdminUser },
    global: { stubs: { BaseDialog: { props: ['show'], template: '<div v-if="show"><slot /></div>' }, Icon: true, Select: true } }
  })
  await wrapper.setProps({ show: true })
  return wrapper
}

describe('UserBalanceHistoryModal dedicated line transfers', () => {
  it('shows completed, pending and returned holds with the matching credit and request ID', async () => {
    mocks.getUserBalanceHistory.mockResolvedValueOnce({
      items: [
        { id: 5, type: 'dedicated_line_transfer', status: 'pending', value: -0.00000001, code: 'DL-1' },
        { id: 4, type: 'dedicated_line_return', status: 'returned', value: 3, code: 'DL-2' },
        { id: 4, type: 'dedicated_line_transfer', status: 'returned', value: -3, code: 'DL-2' },
        { id: 3, type: 'dedicated_line_transfer', status: 'completed', value: -12.34567891, code: 'DL-1' }
      ],
      total: 4,
      total_recharged: 20
    })
    const wrapper = await openDialog()
    await flushPromises()
    const text = wrapper.text()
    expect(text).toContain('admin.users.lineTransferCompleted')
    expect(text).toContain('admin.users.lineTransferPending')
    expect(text).toContain('admin.users.lineTransferReturned')
    expect(text).toContain('admin.users.typeLineReturn')
    expect(text).toContain('-$12.34567891')
    expect(text).toContain('-$0.00000001')
    expect(text).toContain('-$3.00')
    expect(text).toContain('+$3.00')
    expect(text).toContain('$20.00')
    expect(text.match(/DL-2 · #4/g)).toHaveLength(2)
    expect(text).not.toContain('common.unknown')
  })

  it.each(['dedicated_line_transfer', 'dedicated_line_return'])('filters by %s on page one', async (type) => {
    mocks.getUserBalanceHistory.mockResolvedValueOnce(result(1)).mockResolvedValueOnce(result(2))
    const wrapper = await openDialog()
    await flushPromises()
    const select = wrapper.getComponent({ name: 'Select' })
    expect(select.props('options')).toContainEqual(expect.objectContaining({ value: type }))
    select.vm.$emit('update:modelValue', type)
    select.vm.$emit('change', type)
    await flushPromises()
    expect(mocks.getUserBalanceHistory).toHaveBeenLastCalledWith(1, 1, 15, type)
  })
})

describe('UserBalanceHistoryModal request ordering', () => {
  it('keeps the new user history when an old response finishes later', async () => {
    const old = deferred()
    mocks.getUserBalanceHistory.mockReturnValueOnce(old.promise).mockResolvedValueOnce(result(20))
    const wrapper = await openDialog()
    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true, user: { id: 2, email: 'two@example.com', balance: 2 } as AdminUser })
    await flushPromises()
    old.resolve(result(10))
    await flushPromises()
    expect(wrapper.text()).toContain('History 20')
    expect(wrapper.text()).not.toContain('History 10')
    expect(wrapper.text()).toContain('$20.00')
  })

  it('does not end the current filter loading state when an old request finishes', async () => {
    const old = deferred()
    const current = deferred()
    mocks.getUserBalanceHistory.mockReturnValueOnce(old.promise).mockReturnValueOnce(current.promise)
    const wrapper = await openDialog()
    wrapper.findComponent({ name: 'Select' }).vm.$emit('change', 'balance')
    await flushPromises()
    old.resolve(result(10))
    await flushPromises()
    expect(wrapper.find('svg.animate-spin').exists()).toBe(true)
    expect(wrapper.text()).not.toContain('History 10')
    current.resolve(result(20))
    await flushPromises()
    expect(wrapper.find('svg.animate-spin').exists()).toBe(false)
    expect(wrapper.text()).toContain('History 20')
  })

  it.each(['close', 'unmount'])('ignores failures after %s', async (action) => {
    const pending = deferred()
    mocks.getUserBalanceHistory.mockReturnValueOnce(pending.promise)
    const wrapper = await openDialog()
    if (action === 'close') await wrapper.setProps({ show: false })
    else wrapper.unmount()
    pending.reject(new Error('Stale error'))
    await flushPromises()
    expect(console.error).not.toHaveBeenCalled()
  })

  it('reports a failed request without showing stale records for the previous user', async () => {
    const error = new Error('Current error')
    mocks.getUserBalanceHistory.mockResolvedValueOnce(result(42)).mockRejectedValueOnce(error)
    const wrapper = await openDialog()
    await flushPromises()
    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true, user: { id: 2, email: 'two@example.com', balance: 2 } as AdminUser })
    await flushPromises()
    expect(console.error).toHaveBeenCalledWith('Failed to load balance history:', error)
    expect(wrapper.find('svg.animate-spin').exists()).toBe(false)
    expect(wrapper.get('[role="alert"]').text()).toContain('admin.users.failedToLoadBalanceHistory')
    expect(wrapper.text()).not.toContain('History 42')
    expect(wrapper.text()).not.toContain('$42.00')
  })
})
