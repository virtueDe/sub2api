<template>
  <AppLayout>
    <div class="space-y-4">
      <h1 class="text-xl font-semibold">{{ t('freezeReview.title') }}</h1>
      <form class="card flex flex-wrap items-end gap-3 p-4" @submit.prevent="search">
        <label class="min-w-48 flex-1">
          <span class="input-label">{{ t('freezeReview.user') }}</span>
          <input v-model.trim="user" type="search" class="input" maxlength="256"
            :placeholder="t('freezeReview.userSearch')" autocomplete="off" />
        </label>
        <label class="min-w-40 flex-1">
          <span class="input-label">{{ t('freezeReview.group') }}</span>
          <Select v-model="group" :options="groupOptions" :aria-label="t('freezeReview.group')" searchable />
          <span v-if="groupsError" class="mt-1 block text-xs text-red-600">{{ t('freezeReview.groupsError') }}</span>
        </label>
        <label class="min-w-36 flex-1">
          <span class="input-label">{{ t('freezeReview.status') }}</span>
          <Select v-model="status" :options="statusOptions" :aria-label="t('freezeReview.status')" />
        </label>
        <div>
          <span class="input-label">{{ t('freezeReview.dateRange') }}</span>
          <DateRangePicker v-model:start-date="startDate" v-model:end-date="endDate" />
        </div>
        <div class="flex gap-2">
          <button type="submit" class="btn btn-primary">{{ t('common.search') }}</button>
          <button type="button" class="btn btn-secondary" @click="reset">{{ t('common.reset') }}</button>
        </div>
      </form>

      <p v-if="feedback" role="status" class="text-sm" :class="feedbackClass">{{ t(feedback) }}</p>
      <div v-if="batchFeedback" class="space-y-2 text-sm">
        <p role="status" :class="batchFeedback.issues.length ? 'text-amber-700 dark:text-amber-400' : 'text-green-700 dark:text-green-400'">
          {{ t('freezeReview.batchResult', { released: batchFeedback.released, failed: batchFeedback.issues.length }) }}
        </p>
        <details v-if="batchFeedback.issues.length" class="space-y-1">
          <summary class="cursor-pointer">{{ t('freezeReview.batchIssueDetails') }}</summary>
          <ul class="space-y-1 pl-4 text-gray-600 dark:text-gray-400">
            <li v-for="issue in batchFeedback.issues" :key="issue.id">
              <span class="break-all font-mono">{{ issue.requestID }}</span>
              <span class="ml-2">{{ t(issue.status === 'conflict' ? 'freezeReview.releaseConflict' : 'freezeReview.releaseError') }}</span>
            </li>
          </ul>
        </details>
      </div>
      <div class="card">
        <div v-if="selectableRows.length && !loading && !loadError" class="flex flex-wrap items-center gap-3 border-b border-gray-200 px-4 py-3 dark:border-dark-700">
          <button type="button" class="btn btn-secondary btn-sm" :disabled="!selectedIds.length || submitting" @click="openBatchRelease">
            {{ t('freezeReview.batchReview') }}
          </button>
          <span class="text-sm text-gray-500">
            {{ t('freezeReview.batchSelection', { count: selectedIds.length, max: MAX_FREEZE_REVIEW_BATCH_SIZE }) }}
          </span>
        </div>
        <div class="overflow-x-auto">
          <table class="w-full text-left text-sm">
            <thead class="border-b border-gray-200 dark:border-dark-700">
              <tr>
                <th scope="col" class="w-12 px-4 py-3">
                  <input v-if="selectableRows.length && !loading && !loadError" type="checkbox"
                    :checked="allSelected" :indeterminate.prop="selectedIds.length > 0 && !allSelected"
                    :aria-label="t('freezeReview.selectPage', { max: MAX_FREEZE_REVIEW_BATCH_SIZE })"
                    :disabled="submitting" @change="togglePageSelection" />
                </th>
                <th v-for="column in columns" :key="column" scope="col" class="whitespace-nowrap px-4 py-3 font-medium">
                  {{ t(`freezeReview.${column}`) }}
                </th>
              </tr>
            </thead>
            <tbody class="divide-y divide-gray-100 dark:divide-dark-700" :aria-busy="loading">
              <tr v-if="loading || loadError || rows.length === 0">
                <td :colspan="columns.length + 1" class="px-4 py-10 text-center text-gray-500" aria-live="polite">
                  {{ t(loadError ? 'freezeReview.loadError' : loading ? 'common.loading' : 'freezeReview.empty') }}
                </td>
              </tr>
              <tr v-for="row in rows" v-else :key="row.id">
                <td class="px-4 py-3">
                  <input v-if="row.can_release" v-model="selectedIds" type="checkbox" :value="row.id"
                    :aria-label="t('freezeReview.selectRecord', { id: row.request_id })"
                    :disabled="submitting || (selectedIds.length >= MAX_FREEZE_REVIEW_BATCH_SIZE && !selectedIds.includes(row.id))" />
                </td>
                <td class="min-w-44 break-all px-4 py-3">
                  {{ userLabel(row) }}
                  <span v-if="row.user_email && row.username" class="block text-xs text-gray-500">{{ row.username }}</span>
                  <span class="block text-xs text-gray-500">#{{ row.user_id }}</span>
                </td>
                <td class="whitespace-nowrap px-4 py-3 font-medium tabular-nums">{{ amount(row) }}</td>
                <td class="min-w-44 px-4 py-3">
                  <span class="whitespace-nowrap">{{ formatDateTime(row.requested_at) }}</span>
                  <span class="block max-w-48 break-all font-mono text-xs text-gray-500" :title="t('freezeReview.requestID')">
                    {{ row.request_id }}
                  </span>
                </td>
                <td class="min-w-28 break-words px-4 py-3">{{ entityLabel(row.group_name, row.group_id) }}</td>
                <td class="min-w-28 break-words px-4 py-3">{{ entityLabel(row.account_name, row.account_id) }}</td>
                <td class="min-w-36 px-4 py-3">
                  <span class="font-medium" :class="statusColors[row.status]">{{ t(`freezeReview.${row.status}`) }}</span>
                  <span v-if="row.reason" class="block text-xs text-gray-500">{{ t(`freezeReview.${row.reason}`, row.reason) }}</span>
                </td>
                <td class="min-w-28 px-4 py-3">
                  <button v-if="row.can_release" type="button" class="btn btn-secondary btn-sm" :disabled="submitting" @click="openRelease(row)">
                    {{ t('freezeReview.release') }}
                  </button>
                  <div v-else-if="row.status === 'released'" class="max-w-52 space-y-1 break-words text-xs text-gray-500">
                    <div>{{ row.released_by ? entityLabel(row.releaser, row.released_by) : t('freezeReview.automatic') }}</div>
                    <div v-if="row.released_at">{{ formatDateTime(row.released_at) }}</div>
                    <div v-if="row.release_reason" class="whitespace-pre-wrap">{{ row.release_reason }}</div>
                  </div>
                  <span v-else aria-hidden="true">—</span>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
        <Pagination v-if="total > 0" :total="total" :page="page" :page-size="pageSize"
          @update:page="changePage" @update:page-size="changePageSize" />
      </div>
    </div>

    <BaseDialog :show="releaseDialog !== null"
      :title="t(releaseDialog?.kind === 'batch' ? 'freezeReview.batchReleaseTitle' : 'freezeReview.releaseTitle')" :close-on-escape="!submitting"
      :show-close-button="!submitting" @close="closeRelease">
      <form v-if="releaseDialog" class="space-y-4" @submit.prevent="release">
        <template v-if="releaseDialog.kind === 'batch'">
          <p class="text-sm">{{ t('freezeReview.confirmBatchRelease', { count: releaseDialog.rows.length }) }}</p>
          <ul class="max-h-48 divide-y divide-gray-100 overflow-y-auto rounded-lg border border-gray-200 text-sm dark:divide-dark-700 dark:border-dark-700">
            <li v-for="row in releaseDialog.rows" :key="row.id" class="flex items-start justify-between gap-3 px-3 py-2">
              <div class="min-w-0 break-all">
                {{ userLabel(row) }}
                <span class="block font-mono text-xs text-gray-500">{{ row.request_id }}</span>
              </div>
              <span class="shrink-0 tabular-nums">{{ amount(row) }}</span>
            </li>
          </ul>
        </template>
        <p v-else class="text-sm">
          {{ t('freezeReview.confirmRelease', { user: userLabel(releaseDialog.row), amount: amount(releaseDialog.row) }) }}
        </p>
        <label class="block">
          <span class="input-label">{{ t('freezeReview.releaseReason') }}</span>
          <textarea v-model="reason" required maxlength="500" rows="3" class="input resize-y" :disabled="submitting" />
        </label>
        <div class="flex justify-end gap-2">
          <button type="button" class="btn btn-secondary" :disabled="submitting" @click="closeRelease">{{ t('common.cancel') }}</button>
          <button type="submit" class="btn btn-primary" :disabled="submitting || !reason.trim()">
            {{ t(submitting ? 'common.loading' : releaseDialog.kind === 'batch' ? 'freezeReview.releaseSelected' : 'freezeReview.release') }}
          </button>
        </div>
      </form>
    </BaseDialog>
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  freezeReviewAPI,
  MAX_FREEZE_REVIEW_BATCH_SIZE,
  type FreezeReviewFilters,
  type FreezeReviewRecord,
  type FreezeReviewReleaseResult,
  type FreezeReviewStatus
} from '@/api/admin/freezeReview'
import AppLayout from '@/components/layout/AppLayout.vue'
import BaseDialog from '@/components/common/BaseDialog.vue'
import DateRangePicker from '@/components/common/DateRangePicker.vue'
import Pagination from '@/components/common/Pagination.vue'
import Select from '@/components/common/Select.vue'
import { getPersistedPageSize } from '@/composables/usePersistedPageSize'
import { formatDateTime } from '@/utils/format'

const { t } = useI18n()
const columns = ['user', 'amount', 'requestedAt', 'group', 'account', 'status', 'action'] as const
const statusColors = {
  pending: 'text-amber-700 dark:text-amber-400',
  releasing: 'text-blue-700 dark:text-blue-400',
  released: 'text-green-700 dark:text-green-400'
}
const user = ref('')
const group = ref<number | null>(null)
const status = ref<FreezeReviewStatus | null>('pending')
const startDate = ref('')
const endDate = ref('')
const filters = ref<FreezeReviewFilters>({ status: 'pending' })
const rows = ref<FreezeReviewRecord[]>([])
const groups = ref<{ id: number; name: string }[]>([])
const total = ref(0)
const page = ref(1)
const pageSize = ref(getPersistedPageSize())
const loading = ref(false)
const loadError = ref(false)
const groupsError = ref(false)
const selectedIds = ref<number[]>([])
const selectableRows = computed(() => rows.value.filter(row => row.can_release))
const allSelected = computed(() =>
  selectableRows.value.length > 0 &&
  selectedIds.value.length === Math.min(selectableRows.value.length, MAX_FREEZE_REVIEW_BATCH_SIZE)
)
const releaseDialog = ref<{ kind: 'single'; row: FreezeReviewRecord } | { kind: 'batch'; rows: FreezeReviewRecord[] } | null>(null)
const reason = ref('')
const submitting = ref(false)
const feedback = ref('')
const batchFeedback = ref<{ released: number; issues: (FreezeReviewReleaseResult & { requestID: string })[] } | null>(null)
const feedbackClass = computed(() => feedback.value === 'freezeReview.releaseSuccess' ? 'text-green-700 dark:text-green-400' : 'text-red-700 dark:text-red-400')
let listRequest: AbortController | undefined
let groupsRequest: AbortController | undefined
let disposed = false

const groupOptions = computed(() => [
  { value: null, label: t('freezeReview.allGroups') },
  ...groups.value.map(({ id, name }) => ({ value: id, label: entityLabel(name, id) }))
])
const statusOptions = computed(() => [
  { value: null, label: t('freezeReview.allStatuses') },
  ...Object.keys(statusColors).map(value => ({ value, label: t(`freezeReview.${value}`) }))
])

function userLabel(row: FreezeReviewRecord) {
  return row.user_email || row.username || `#${row.user_id}`
}

function entityLabel(name: string, id: number | null) {
  return name || (id !== null ? `#${id}` : t('freezeReview.unknown'))
}

function amount(row: FreezeReviewRecord) {
  return `$${row.amount.replace(/(\.\d{2}\d*?)0+$/, '$1')}`
}

async function load() {
  listRequest?.abort()
  const request = new AbortController()
  listRequest = request
  loading.value = true
  loadError.value = false
  try {
    const data = await freezeReviewAPI.list({ ...filters.value, page: page.value, page_size: pageSize.value }, request.signal)
    if (request.signal.aborted) return
    if (!data.items.length && page.value > Math.max(1, data.pages)) {
      page.value = Math.max(1, data.pages)
      return await load()
    }
    rows.value = data.items
    total.value = data.total
    const selectableIds = new Set(selectableRows.value.map(row => row.id))
    selectedIds.value = selectedIds.value.filter(id => selectableIds.has(id))
  } catch {
    if (!request.signal.aborted) {
      loadError.value = true
      total.value = 0
      selectedIds.value = []
    }
  } finally {
    if (listRequest === request) loading.value = false
  }
}

async function loadGroups() {
  groupsRequest?.abort()
  const request = new AbortController()
  groupsRequest = request
  try {
    const data = await freezeReviewAPI.groups(request.signal)
    if (!request.signal.aborted) {
      groups.value = data
      groupsError.value = false
    }
  } catch {
    if (!request.signal.aborted) groupsError.value = true
  }
}

function search() {
  selectedIds.value = []
  filters.value = {
    user: user.value || undefined,
    group_id: group.value ?? undefined,
    start_date: startDate.value || undefined,
    end_date: endDate.value || undefined,
    status: status.value ?? undefined
  }
  page.value = 1
  void load()
  void loadGroups()
}

function reset() {
  user.value = startDate.value = endDate.value = ''
  group.value = null
  status.value = 'pending'
  search()
}

function changePage(value: number) {
  selectedIds.value = []
  page.value = value
  void load()
}

function changePageSize(value: number) {
  pageSize.value = value
  changePage(1)
}

function openRelease(row: FreezeReviewRecord) {
  feedback.value = ''
  batchFeedback.value = null
  reason.value = ''
  releaseDialog.value = { kind: 'single', row }
}

function togglePageSelection() {
  if (allSelected.value) {
    selectedIds.value = []
    return
  }
  const ids = new Set(selectedIds.value)
  for (const row of selectableRows.value) {
    if (ids.size >= MAX_FREEZE_REVIEW_BATCH_SIZE) break
    ids.add(row.id)
  }
  selectedIds.value = [...ids]
}

function openBatchRelease() {
  const selectedRows = selectableRows.value.filter(row => selectedIds.value.includes(row.id))
  if (!selectedRows.length) return
  feedback.value = ''
  batchFeedback.value = null
  reason.value = ''
  releaseDialog.value = { kind: 'batch', rows: selectedRows }
}

function closeRelease() {
  if (!submitting.value) releaseDialog.value = null
}

async function release() {
  const dialog = releaseDialog.value
  const releaseReason = reason.value.trim()
  if (!dialog || submitting.value || !releaseReason) return
  submitting.value = true
  try {
    if (dialog.kind === 'single') {
      await freezeReviewAPI.release(dialog.row.id, releaseReason)
      feedback.value = 'freezeReview.releaseSuccess'
    } else {
      const requestIDs = new Map(dialog.rows.map(row => [row.id, row.request_id]))
      const results = await freezeReviewAPI.batchRelease(dialog.rows.map(row => row.id), releaseReason)
      const issues = results
        .filter(result => result.status !== 'released')
        .map(result => ({ ...result, requestID: requestIDs.get(result.id) ?? `#${result.id}` }))
      batchFeedback.value = { released: results.length - issues.length, issues }
    }
  } catch (err) {
    const statusCode = (err as { status?: number } | null)?.status
    feedback.value = dialog.kind === 'batch' ? 'freezeReview.batchReleaseError'
      : statusCode === 409 || statusCode === 404 ? 'freezeReview.releaseConflict' : 'freezeReview.releaseError'
  } finally {
    if (dialog.kind === 'batch') selectedIds.value = []
    submitting.value = false
    releaseDialog.value = null
    if (!disposed) void load()
  }
}

onMounted(search)
onUnmounted(() => {
  disposed = true
  listRequest?.abort()
  groupsRequest?.abort()
})
</script>
