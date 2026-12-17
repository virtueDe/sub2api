<template>
  <AppLayout>
    <div class="space-y-4">
      <form class="card flex flex-wrap items-end gap-3 p-4" @submit.prevent="search">
        <label class="min-w-40 flex-1">
          <span class="input-label">{{ t('videoTasks.taskId') }}</span>
          <input v-model.trim="taskId" class="input" type="search" autocomplete="off" />
        </label>
        <label v-if="props.admin" class="min-w-40 flex-1">
          <span class="input-label">{{ t('videoTasks.userEmail') }}</span>
          <input v-model.trim="userEmail" class="input" type="search" autocomplete="off" />
        </label>
        <label class="min-w-36 flex-1">
          <span class="input-label">{{ t('videoTasks.model') }}</span>
          <Select v-model="model" :aria-label="t('videoTasks.model')" :options="modelOptions" searchable />
        </label>
        <label class="min-w-36 flex-1">
          <span class="input-label">{{ t('videoTasks.group') }}</span>
          <Select v-model="group" :aria-label="t('videoTasks.group')" :options="groupOptions" searchable />
        </label>
        <label class="min-w-36 flex-1">
          <span class="input-label">{{ t('videoTasks.status') }}</span>
          <Select v-model="status" :aria-label="t('videoTasks.status')" :options="statusOptions" />
        </label>
        <div>
          <span class="input-label">{{ t('videoTasks.timeRange') }}</span>
          <DateRangePicker v-model:start-date="startDate" v-model:end-date="endDate" />
        </div>
        <div class="flex gap-2">
          <button type="submit" class="btn btn-primary">{{ t('common.search') }}</button>
          <button type="button" class="btn btn-secondary" @click="reset">{{ t('common.reset') }}</button>
        </div>
      </form>

      <div class="card">
        <div class="flex flex-wrap items-center gap-3 px-4 py-3">
          <button type="button" class="btn btn-primary" :disabled="batchDownloading || !chosenDownloads.length"
            @click="downloadBatch">{{ t('videoTasks.batchDownload') }}</button>
          <span v-if="batchDownloading" class="text-sm text-gray-500" role="status">
            {{ t('videoTasks.batchDownloadProgress', batchProgress) }}
          </span>
          <span v-else class="text-sm text-gray-500">{{ t('videoTasks.batchDownloadSelected', { count: chosenDownloads.length }) }}</span>
          <p v-if="!props.admin" role="note"
            class="flex items-start gap-2 rounded-lg bg-amber-50 px-3 py-2 text-sm leading-5 text-amber-800 dark:bg-amber-900/20 dark:text-amber-200">
            <Icon name="clock" size="sm" class="mt-0.5 shrink-0" aria-hidden="true" />
            {{ t('videoTasks.linkExpiryNotice') }}
          </p>
        </div>
        <div v-if="batchResult" class="px-4 pb-3 text-sm" role="status">
          <p>{{ t('videoTasks.batchDownloadResult', { success: batchResult.success, failed: batchResult.failed.length }) }}</p>
          <p v-if="batchResult.sizeLimit" class="text-amber-700 dark:text-amber-400">{{ t('videoTasks.batchDownloadTooLarge') }}</p>
          <p v-if="batchResult.failed.length" class="mt-1 max-h-24 overflow-auto break-all text-amber-700 dark:text-amber-400">
            {{ t('videoTasks.batchDownloadFailedTasks', { tasks: batchResult.failed.join(', ') }) }}
          </p>
        </div>
        <p v-if="batchError" class="px-4 pb-3 text-sm text-red-600 dark:text-red-400" role="alert">{{ t('videoTasks.downloadError') }}</p>
        <div class="overflow-x-auto">
          <table class="w-full whitespace-nowrap text-left text-sm">
            <thead class="border-b border-gray-200 text-gray-500 dark:border-dark-700 dark:text-gray-400">
              <tr>
                <th scope="col" class="pl-4 py-3">
                  <input type="checkbox" class="rounded border-gray-300 text-primary-600 dark:border-dark-600 dark:bg-dark-800"
                    :aria-label="t('videoTasks.selectDownloadable')"
                    :disabled="batchDownloading || !downloadableRows.length"
                    :checked="downloadableRows.length > 0 && chosenDownloads.length === downloadableRows.length"
                    :indeterminate="chosenDownloads.length > 0 && chosenDownloads.length < downloadableRows.length"
                    @change="togglePageDownloads" />
                </th>
                <th scope="col" class="px-4 py-3">#</th>
                <th v-for="column in columns" :key="column" scope="col" class="px-4 py-3 font-medium">
                  {{ t(`videoTasks.${column}`) }}
                </th>
              </tr>
            </thead>
            <tbody class="divide-y divide-gray-100 dark:divide-dark-700" :aria-busy="loading">
              <tr v-if="loadError || rows.length === 0">
                <td :colspan="columns.length + 2" class="px-4 py-10 text-center text-gray-500" aria-live="polite">
                  {{ loadError ? t('videoTasks.loadError') : loading ? t('common.loading') : t('videoTasks.empty') }}
                </td>
              </tr>
              <tr v-for="(row, index) in rows" v-else :key="row.id" class="hover:bg-gray-50 dark:hover:bg-dark-800">
                <td class="pl-4 py-3">
                  <input v-if="row.can_download" v-model="downloadIds" type="checkbox" :value="row.id"
                    class="rounded border-gray-300 text-primary-600 dark:border-dark-600 dark:bg-dark-800"
                    :aria-label="t('videoTasks.selectDownload', { task: row.task_id })" :disabled="batchDownloading" />
                </td>
                <td class="px-4 py-3 text-gray-500 tabular-nums">{{ (page - 1) * pageSize + index + 1 }}</td>
                <td v-if="admin" class="px-4 py-3">
                  <span class="block max-w-36 truncate" :title="row.owner">{{ row.owner || row.user_id }}</span>
                </td>
                <td class="px-4 py-3">{{ formatDateTime(row.submitted_at) }}</td>
                <td class="px-4 py-3">{{ row.status === 'succeeded' && row.finished_at ? formatDateTime(row.finished_at) : '—' }}</td>
                <td class="px-4 py-3">
                  <span class="block min-w-40 max-w-64 whitespace-normal break-all font-mono text-xs">{{ row.task_id }}</span>
                </td>
                <td class="px-4 py-3">{{ row.model || '—' }}</td>
                <td class="px-4 py-3 tabular-nums">{{ elapsed(row) }}</td>
                <td class="px-4 py-3">
                  <span class="inline-flex items-center gap-1.5" :class="statusColors[row.status]">
                    <span class="h-1.5 w-1.5 rounded-full bg-current" aria-hidden="true"></span>
                    {{ t(`videoTasks.${row.status}`) }}
                  </span>
                </td>
                <td class="px-4 py-3 tabular-nums">
                  <span v-if="row.status === 'in_progress' && row.estimated_cost !== null" class="mr-1 text-xs text-gray-500">
                    {{ t('videoTasks.estimated') }}
                  </span>
                  {{ charge(row) }}
                </td>
                <td class="px-4 py-3">
                  <div v-if="row.progress !== null" class="flex items-center gap-2 tabular-nums">
                    <div class="h-1.5 w-16 overflow-hidden rounded-full bg-gray-200 dark:bg-dark-600"
                      role="progressbar" :aria-label="t('videoTasks.progress')" :aria-valuenow="row.progress">
                      <div class="h-full rounded-full bg-primary-500" :style="{ width: `${row.progress}%` }"></div>
                    </div>
                    {{ row.progress }}%
                  </div>
                  <span v-else>—</span>
                </td>
                <td class="px-4 py-3">
                  <button type="button" class="font-medium text-primary-600 hover:underline dark:text-primary-400"
                    @click="openDetail(row.id)">{{ t('videoTasks.details') }}</button>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
        <Pagination v-if="total > 0" :total="total" :page="page" :page-size="pageSize"
          @update:page="changePage" @update:page-size="changePageSize" />
      </div>
    </div>

    <BaseDialog :show="detailOpen" :title="t('videoTasks.details')" width="wide" @close="closeDetail">
      <div v-if="detailLoading" class="py-4 text-sm text-gray-500" role="status">{{ t('common.loading') }}</div>
      <p v-else-if="detailError" class="text-sm text-red-600 dark:text-red-400" role="alert">{{ t('videoTasks.loadError') }}</p>
      <div v-else-if="selected" class="space-y-4 text-sm">
        <dl class="grid grid-cols-2 gap-3">
          <div class="col-span-2"><dt class="text-gray-500">{{ t('videoTasks.taskId') }}</dt><dd class="break-all font-mono">{{ selected.task_id }}</dd></div>
          <div><dt class="text-gray-500">{{ t('videoTasks.model') }}</dt><dd class="break-words">{{ selected.model || '—' }}</dd></div>
          <div><dt class="text-gray-500">{{ t('videoTasks.group') }}</dt><dd class="break-words">{{ selected.group_name || '—' }}</dd></div>
          <div v-if="selected.estimated_cost !== null"><dt class="text-gray-500">{{ t('videoTasks.estimated') }}</dt><dd>{{ money(selected.estimated_cost) }}</dd></div>
          <div><dt class="text-gray-500">{{ t('videoTasks.cost') }}</dt><dd>{{ charge(selected) }}</dd></div>
        </dl>
        <p v-if="!selected.detail" class="text-gray-500">{{ t('videoTasks.detailExpired') }}</p>
        <template v-else>
          <div v-for="section in prompts" :key="section.key">
            <h3 class="mb-1 font-medium">{{ t(`videoTasks.${section.key}`) }}</h3>
            <div class="max-h-40 space-y-2 overflow-auto rounded-lg bg-gray-50 p-3 dark:bg-dark-800">
              <p v-for="(prompt, index) in section.values" :key="index" class="whitespace-pre-wrap break-words">{{ prompt }}</p>
              <p v-if="section.values.length === 0">—</p>
            </div>
          </div>
          <div>
            <h3 class="mb-1 font-medium">{{ t('videoTasks.upstreamParameters') }}</h3>
            <pre v-if="selected.detail.upstream_parameters" class="max-h-64 overflow-auto whitespace-pre-wrap break-all rounded-lg bg-gray-50 p-3 text-xs dark:bg-dark-800">{{ selected.detail.upstream_parameters }}</pre>
            <p v-else class="text-gray-500">{{ t('videoTasks.upstreamParametersUnavailable') }}</p>
          </div>
          <div v-for="section in links" :key="section.key">
            <h3 class="mb-1 font-medium">{{ t(`videoTasks.${section.key}`) }}</h3>
            <ul v-if="section.values.length" class="max-h-36 space-y-1 overflow-auto">
              <li v-for="url in section.values" :key="url">
                <a :href="url" target="_blank" rel="noopener noreferrer" class="break-all text-primary-600 hover:underline dark:text-primary-400">{{ url }}</a>
              </li>
            </ul>
            <button v-else-if="section.key === 'results' && selected.can_download" type="button" class="btn btn-secondary"
              :disabled="downloading" @click="downloadVideo">{{ t('videoTasks.download') }}</button>
            <p v-else>—</p>
          </div>
          <p v-if="downloadError" class="text-red-600 dark:text-red-400" role="alert">{{ t('videoTasks.downloadError') }}</p>
          <div v-if="selected.detail.failure">
            <h3 class="mb-1 font-medium">{{ t('videoTasks.failure') }}</h3>
            <p class="break-words">{{ selected.detail.failure }}</p>
          </div>
        </template>
      </div>
    </BaseDialog>
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { saveAs } from 'file-saver'
import { videoTasksAPI, type VideoTask, type VideoTaskFilters, type VideoTaskOptions, type VideoTaskStatus } from '@/api/videoTasks'
import AppLayout from '@/components/layout/AppLayout.vue'
import BaseDialog from '@/components/common/BaseDialog.vue'
import DateRangePicker from '@/components/common/DateRangePicker.vue'
import Pagination from '@/components/common/Pagination.vue'
import Select from '@/components/common/Select.vue'
import Icon from '@/components/icons/Icon.vue'
import { getPersistedPageSize } from '@/composables/usePersistedPageSize'
import { formatDateTime } from '@/utils/format'
import { sanitizeUrl } from '@/utils/url'

const props = defineProps<{ admin: boolean }>()
const { t } = useI18n()
const api = computed(() => videoTasksAPI(props.admin))
const columns = computed(() => [
  ...(props.admin ? ['owner'] : []), 'submittedAt', 'finishedAt', 'taskId', 'model', 'elapsed', 'status', 'cost', 'progress', 'details'
])
const statusColors = {
  in_progress: 'text-blue-700 dark:text-blue-400',
  succeeded: 'text-green-700 dark:text-green-400',
  failed: 'text-red-700 dark:text-red-400'
}

const taskId = ref('')
const userEmail = ref('')
const model = ref<string | null>(null)
const group = ref<number | null>(null)
const status = ref<VideoTaskStatus | null>(null)
const startDate = ref('')
const endDate = ref('')
const page = ref(1)
const pageSize = ref(getPersistedPageSize())
const total = ref(0)
const filters = ref<Omit<VideoTaskFilters, 'page' | 'page_size'>>({})
const options = ref<VideoTaskOptions>({ models: [], groups: [] })
const rows = ref<VideoTask[]>([])
const loading = ref(false)
const loadError = ref(false)
const now = ref(Date.now())
const downloadIds = ref<number[]>([])
const batchDownloading = ref(false)
const batchProgress = ref({ done: 0, total: 0 })
const batchResult = ref<{ success: number; failed: string[]; sizeLimit: boolean }>()
const batchError = ref(false)
const maxBatchVideoBytes = 512 * 1024 * 1024
let listRequest: AbortController | undefined
let optionsRequest: AbortController | undefined
let batchRequest: AbortController | undefined
let timer: ReturnType<typeof setInterval> | undefined

const downloadableRows = computed(() => rows.value.filter(row => row.can_download))
const chosenDownloads = computed(() => {
  const ids = new Set(downloadIds.value)
  return downloadableRows.value.filter(row => ids.has(row.id))
})

function togglePageDownloads(event: Event) {
  const { checked } = event.target as HTMLInputElement
  downloadIds.value = checked ? downloadableRows.value.map(row => row.id) : []
}

const modelOptions = computed(() => [
  { value: null, label: t('videoTasks.allModels') },
  ...options.value.models.map(value => ({ value, label: value }))
])
const groupOptions = computed(() => [
  { value: null, label: t('videoTasks.allGroups') },
  ...options.value.groups.map(({ id, name }) => ({ value: id, label: name || String(id) }))
])
const statusOptions = computed(() => [
  { value: null, label: t('videoTasks.allStatuses') },
  ...(Object.keys(statusColors) as VideoTaskStatus[]).map(value => ({ value, label: t(`videoTasks.${value}`) }))
])

async function load(quiet = false) {
  listRequest?.abort()
  const request = new AbortController()
  listRequest = request
  if (!quiet) {
    loading.value = true
    loadError.value = false
    rows.value = []
    downloadIds.value = []
    batchResult.value = undefined
    batchError.value = false
  }
  try {
    const data = await api.value.list({ ...filters.value, page: page.value, page_size: pageSize.value }, request.signal)
    if (request.signal.aborted) return
    rows.value = data.items
    const visibleDownloadIds = new Set(downloadableRows.value.map(row => row.id))
    downloadIds.value = downloadIds.value.filter(id => visibleDownloadIds.has(id))
    total.value = data.total
    now.value = Date.now()
    loadError.value = false
  } catch {
    if (!request.signal.aborted && !quiet) loadError.value = true
  } finally {
    if (listRequest === request) {
      listRequest = undefined
      loading.value = false
    }
  }
}

async function loadOptions() {
  optionsRequest?.abort()
  const request = new AbortController()
  optionsRequest = request
  try {
    const data = await api.value.options(request.signal)
    if (!request.signal.aborted) options.value = data
  } catch {
    // Keep filters already loaded. A new search retries the options request.
  }
}

function search() {
  filters.value = {
    task_id: taskId.value || undefined, model: model.value || undefined, group_id: group.value ?? undefined,
    user_email: props.admin ? userEmail.value || undefined : undefined,
    status: status.value ?? undefined, start_date: startDate.value || undefined, end_date: endDate.value || undefined
  }
  page.value = 1
  void load()
  void loadOptions()
}

function reset() {
  taskId.value = userEmail.value = startDate.value = endDate.value = ''
  model.value = group.value = status.value = null
  search()
}

function changePage(value: number) {
  page.value = value
  void load()
}

function changePageSize(value: number) {
  pageSize.value = value
  changePage(1)
}

function elapsed(row: VideoTask) {
  const end = row.finished_at ? Date.parse(row.finished_at) : now.value
  const seconds = Math.max(0, Math.floor((end - Date.parse(row.submitted_at)) / 1000))
  if (seconds < 60) return t('videoTasks.seconds', { count: seconds })
  return t('videoTasks.minutesSeconds', { minutes: Math.floor(seconds / 60), seconds: seconds % 60 })
}

const money = (amount: number) => `$${amount.toFixed(8).replace(/(\.\d{2}.*?)0+$/, '$1')}`

function charge(row: VideoTask) {
  if (row.status === 'failed') return money(0)
  if (row.status === 'succeeded') return row.actual_cost === null ? t('videoTasks.pendingBilling') : money(row.actual_cost)
  return row.estimated_cost === null ? '—' : money(row.estimated_cost)
}

const detailOpen = ref(false)
const detailLoading = ref(false)
const detailError = ref(false)
const selected = ref<VideoTask>()
const downloading = ref(false)
const downloadError = ref(false)
let detailRequest: AbortController | undefined
let downloadRequest: AbortController | undefined
const prompts = computed(() => [
  { key: 'original', values: selected.value?.detail?.original.prompts ?? [] },
  { key: 'upstream', values: selected.value?.detail?.upstream.prompts ?? [] }
])
const links = computed(() => {
  const detail = selected.value?.detail
  const clean = (urls: string[]) => [...new Set(urls.map(url => sanitizeUrl(url)).filter(Boolean))]
  const result = [{ key: 'references', values: clean([...(detail?.original.references ?? []), ...(detail?.upstream.references ?? [])]) }]
  if (selected.value?.status === 'succeeded') result.push({ key: 'results', values: clean(detail?.results ?? []) })
  return result
})

async function openDetail(id: number) {
  closeDetail()
  const request = new AbortController()
  detailRequest = request
  detailOpen.value = detailLoading.value = true
  try {
    const detail = await api.value.detail(id, request.signal)
    if (!request.signal.aborted) selected.value = detail
  } catch {
    if (!request.signal.aborted) detailError.value = true
  } finally {
    if (!request.signal.aborted) detailLoading.value = false
  }
}

function closeDetail() {
  detailRequest?.abort()
  downloadRequest?.abort()
  detailOpen.value = detailError.value = downloadError.value = downloading.value = false
  selected.value = undefined
}

async function downloadVideo() {
  if (!selected.value) return
  const task = selected.value
  const request = new AbortController()
  downloadRequest = request
  downloading.value = true
  downloadError.value = false
  try {
    const video = await api.value.download(task.id, request.signal)
    if (!request.signal.aborted) saveAs(video, `${task.task_id}.mp4`)
  } catch {
    if (!request.signal.aborted) downloadError.value = true
  } finally {
    if (!request.signal.aborted) downloading.value = false
  }
}

async function downloadBatch() {
  const tasks = chosenDownloads.value
  if (!tasks.length || batchDownloading.value) return

  const downloadApi = api.value
  const request = new AbortController()
  batchRequest = request
  batchDownloading.value = true
  batchError.value = false
  batchResult.value = undefined
  batchProgress.value = { done: 0, total: tasks.length }

  try {
    const { BlobReader, BlobWriter, ZipWriter } = await import('@zip.js/zip.js')
    request.signal.throwIfAborted()
    const zip = new ZipWriter(new BlobWriter('application/zip'), { useWebWorkers: false })
    const failed: VideoTask[] = []
    let totalBytes = 0
    let sizeLimit = false
    for (const task of tasks) {
      let video: Blob | undefined
      try {
        const content = await downloadForArchive(downloadApi, task.id, request.signal)
        const mediaType = content.type.split(';', 1)[0]
        if (content.size > 0 && (!mediaType || mediaType.startsWith('video/') || mediaType === 'application/octet-stream')) {
          video = content
        }
      } catch {
        request.signal.throwIfAborted()
      }
      request.signal.throwIfAborted()
      if (!video) {
        failed.push(task)
      } else if (totalBytes + video.size > maxBatchVideoBytes) {
        sizeLimit = true
        failed.push(task)
      } else {
        const taskName = task.task_id.replace(/[^\p{L}\p{N}._-]/gu, '_').slice(0, 100)
        const mediaType = video.type.split(';', 1)[0]
        const extension = mediaType === 'video/webm' ? 'webm' : mediaType === 'video/quicktime' ? 'mov' : 'mp4'
        await zip.add(`${task.id}-${taskName}.${extension}`, new BlobReader(video), { level: 0, signal: request.signal })
        totalBytes += video.size
      }
      batchProgress.value.done += 1
    }
    const archive = await zip.close()
    request.signal.throwIfAborted()
    const success = tasks.length - failed.length
    if (success > 0) saveAs(archive, 'video-tasks.zip')
    batchResult.value = { success, failed: failed.map(task => task.task_id), sizeLimit }
    const failedIds = new Set(failed.map(task => task.id))
    downloadIds.value = downloadIds.value.filter(id => failedIds.has(id))
  } catch {
    if (!request.signal.aborted) batchError.value = true
  } finally {
    if (batchRequest === request) {
      batchRequest = undefined
      batchDownloading.value = false
    }
  }
}

async function downloadForArchive(downloadApi: ReturnType<typeof videoTasksAPI>, id: number, signal: AbortSignal) {
  try {
    return await downloadApi.download(id, signal, true)
  } catch (error) {
    const failure = error as { status?: number; retry_after_seconds?: number } | null
    if (failure?.status !== 429) throw error
    const delay = Math.min(Math.max(failure.retry_after_seconds ?? 60, 1), 60)
    signal.throwIfAborted()
    await new Promise<void>(resolve => {
      const finish = () => {
        clearTimeout(timer)
        signal.removeEventListener('abort', finish)
        resolve()
      }
      const timer = setTimeout(finish, delay * 1000)
      signal.addEventListener('abort', finish, { once: true })
    })
    signal.throwIfAborted()
    return downloadApi.download(id, signal, true)
  }
}

watch(() => props.admin, () => {
  batchRequest?.abort()
  closeDetail()
  options.value = { models: [], groups: [] }
  reset()
})
onMounted(() => {
  void load()
  void loadOptions()
  timer = setInterval(() => {
    if (!document.hidden && !listRequest) void load(true)
  }, 15000)
})
onUnmounted(() => {
  clearInterval(timer)
  listRequest?.abort()
  optionsRequest?.abort()
  batchRequest?.abort()
  closeDetail()
})
</script>
