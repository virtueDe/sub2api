<template>
  <BaseDialog show :width="preview ? 'extra-wide' : 'wide'" :title="t('dedicatedLine.usage.importTitle')" @close="close">
    <div class="space-y-4 text-sm text-gray-700 dark:text-gray-200">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <div class="break-all font-medium">{{ user.email }} · ID {{ user.id }}</div>
        <span class="break-all text-gray-500 dark:text-gray-400">{{ config.name }} · Key ••••{{ config.key_tail }}</span>
      </div>
      <section class="space-y-2 rounded-lg bg-gray-50 p-3 dark:bg-dark-800">
        <div class="flex items-center justify-between gap-2">
          <h3 class="font-medium">{{ t('dedicatedLine.usage.importedDates') }}</h3>
          <button class="btn btn-secondary btn-xs" :disabled="!!datesRequest" @click="loadDates">
            <Icon name="refresh" size="sm" class="mr-1.5" :class="{ 'animate-spin': datesRequest }" />
            {{ t('common.refresh') }}
          </button>
        </div>
        <p v-if="datesRequest" role="status" class="text-xs text-gray-500 dark:text-gray-400">{{ t('common.loading') }}</p>
        <p v-else-if="datesError" role="alert" class="text-xs text-red-600 dark:text-red-400">{{ datesError }}</p>
        <ul v-else-if="importedDates.length" class="flex max-h-28 flex-wrap gap-1.5 overflow-y-auto tabular-nums">
          <li v-for="range in importedDates" :key="range" class="badge badge-gray">{{ range }}</li>
        </ul>
        <p v-else class="text-xs text-gray-500 dark:text-gray-400">{{ t('dedicatedLine.usage.empty') }}</p>
      </section>
      <p v-if="byRecords" class="rounded-lg bg-amber-50 p-3 text-xs leading-5 text-amber-800 dark:bg-amber-900/20 dark:text-amber-200">{{ t('dedicatedLine.models.importHint') }}</p>
      <fieldset :disabled="busy" class="grid min-w-0 gap-4 sm:grid-cols-2">
        <label class="flex cursor-pointer flex-wrap items-center gap-3 rounded-xl border border-dashed border-gray-300 px-4 py-4 hover:border-primary-400 focus-within:ring-2 focus-within:ring-primary-500 dark:border-dark-600 sm:col-span-2">
          <Icon name="upload" size="lg" class="text-primary-600 dark:text-primary-400" />
          <span class="min-w-0 flex-1">
            <span class="block break-all font-medium">{{ file?.name || t('dedicatedLine.usage.choose') }}</span>
            <span class="mt-1 block text-xs leading-5 text-gray-500 dark:text-gray-400">{{ t('dedicatedLine.usage.fileHint') }}</span>
          </span>
          <span class="btn btn-secondary btn-sm">{{ t(file ? 'dedicatedLine.usage.replace' : 'dedicatedLine.usage.browse') }}</span>
          <input class="sr-only" type="file" accept=".csv,text/csv" @change="pick" />
        </label>
        <label class="min-w-0 space-y-1">{{ t('dedicatedLine.usage.start') }}
          <input v-model="start" type="datetime-local" step="1" class="input" />
        </label>
        <label class="min-w-0 space-y-1">{{ t('dedicatedLine.usage.end') }}
          <input v-model="end" type="datetime-local" step="1" class="input" />
        </label>
        <p class="-mt-2 text-xs leading-5 text-gray-500 dark:text-gray-400 sm:col-span-2">{{ t('dedicatedLine.usage.periodHint') }}</p>
      </fieldset>
      <p v-if="start && end && normalizedStart > normalizedEnd" role="alert" class="text-red-600 dark:text-red-400">{{ t('dedicatedLine.usage.invalidRange') }}</p>
      <template v-if="preview">
        <div class="space-y-2 rounded-xl bg-primary-50 p-4 text-primary-900 dark:bg-primary-500/10 dark:text-primary-200">
          <div class="flex flex-wrap justify-between gap-2">
            <span class="font-semibold">{{ t('dedicatedLine.usage.previewCount', { count: preview.count.toLocaleString() }) }}</span>
            <span class="text-xs">{{ t('dedicatedLine.usage.notPublished') }}</span>
          </div>
          <p class="break-all">{{ t('dedicatedLine.usage.token') }} <b>{{ preview.token_name }}</b></p>
          <p class="text-xs">{{ t('dedicatedLine.usage.actual') }} {{ preview.actual_start }} — {{ preview.actual_end }}</p>
        </div>
        <div v-if="byRecords" class="space-y-2">
          <h4 class="font-semibold">{{ t('dedicatedLine.models.chargePreview') }}</h4>
          <p v-if="!preview.billing_periods?.length" class="text-sm text-gray-500">{{ t('dedicatedLine.models.noCharges') }}</p>
          <div v-for="period in preview.billing_periods" :key="period.period_start" class="rounded-lg border border-gray-200 p-3 dark:border-dark-700">
            <div class="mb-2 flex flex-wrap items-center justify-between gap-2 font-medium">
              <span>{{ formatLineBillTime(period.period_start) }} – {{ formatLineBillTime(period.period_end, true) }}</span>
              <span>{{ t('dedicatedLine.models.calls', { count: period.usage_count }) }} · {{ lineMoney(period.amount) }}</span>
            </div>
            <DedicatedLineBillItems :items="period.model_items" />
          </div>
        </div>
        <p v-if="preview.records.length < preview.count" class="text-xs text-gray-500 dark:text-dark-400">
          {{ t('dedicatedLine.usage.sample', { count: preview.records.length }) }}
        </p>
        <DedicatedLineUsageTable :key="page" :rows="preview.records.slice((page - 1) * pageSize, page * pageSize)"
          :page="page" :page-size="pageSize" :total="preview.records.length" @page="page = $event" />
      </template>
      <p v-if="error" role="alert" class="break-words text-red-600 dark:text-red-400">{{ error }}</p>
    </div>
    <template #footer>
      <div v-if="busy" class="mb-3 space-y-1 text-sm text-gray-600 dark:text-gray-300" role="status">
        <div>{{ progressText }}</div>
        <progress v-if="percent !== null" class="block h-1.5 w-full accent-primary-600" max="100" :value="percent" />
      </div>
      <div class="flex flex-wrap items-center justify-end gap-3">
        <label v-if="preview" class="mr-auto flex min-w-0 cursor-pointer items-start gap-2 text-sm text-gray-700 dark:text-gray-200">
          <input v-model="confirmed" type="checkbox" class="mt-1 rounded text-primary-600" :disabled="busy" />
          <span class="break-all">{{ t('dedicatedLine.usage.verify', { token: preview.token_name, email: user.email }) }}</span>
        </label>
        <button class="btn btn-secondary" @click="close">{{ t(publishing ? 'dedicatedLine.usage.background' : 'common.cancel') }}</button>
        <button v-if="preview" class="btn btn-primary" :disabled="busy || !confirmed" @click="publish">
          {{ busy ? t('common.loading') : t(preview.billing_periods?.length ? 'dedicatedLine.models.publish' : 'dedicatedLine.usage.publish') }}
        </button>
        <button v-else class="btn btn-primary" :disabled="busy || !upload" @click="inspect">
          {{ busy ? t('common.loading') : t('dedicatedLine.usage.preview') }}
        </button>
      </div>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import DedicatedLineUsageTable from '@/components/common/DedicatedLineUsageTable.vue'
import DedicatedLineBillItems from '@/components/common/DedicatedLineBillItems.vue'
import Icon from '@/components/icons/Icon.vue'
import { lineUsageAPI, type LineUsagePreview } from '@/api/dedicatedLineUsage'
import { formatLineBillTime, lineMoney, type LineConfig } from '@/api/dedicatedLine'
import type { AdminUser } from '@/types'
import { useAppStore } from '@/stores/app'

const props = defineProps<{ user: AdminUser; config: LineConfig }>()
const emit = defineEmits<{ close: []; published: [] }>()
const byRecords = computed(() => props.config.billing_mode === 'runpay' && props.config.settlement_method === 'records')
const app = useAppStore()
const { t } = useI18n()
const file = shallowRef<File | null>(null)
const start = ref('')
const end = ref('')
const preview = shallowRef<LineUsagePreview | null>(null)
const confirmed = ref(false)
const page = ref(1)
const pageSize = 20
const busy = ref(false)
const publishing = ref(false)
const percent = ref<number | null>(null)
const progressText = ref('')
let uploadController: AbortController | undefined
let previewOwner = props.user.id
const error = ref('')
const importedDates = shallowRef<string[]>([])
const datesRequest = shallowRef<AbortController | null>(null)
const datesError = ref('')

async function loadDates() {
  datesRequest.value?.abort()
  const controller = new AbortController()
  datesRequest.value = controller
  importedDates.value = []
  datesError.value = ''
  try {
    const dates = await lineUsageAPI.importedDates(props.user.id, props.config.id, props.config.revision, controller.signal)
    if (!controller.signal.aborted) importedDates.value = dates
  } catch (e) {
    if (!controller.signal.aborted) datesError.value = (e as Error).message || t('dedicatedLine.loadFailed')
  } finally {
    if (!controller.signal.aborted) datesRequest.value = null
  }
}
watch([() => props.user.id, () => props.config.id, () => props.config.revision], loadDates, { immediate: true })
onBeforeUnmount(() => datesRequest.value?.abort())

const wallTime = (s: string) => s.replace('T', ' ') + (s.length === 16 ? ':00' : '')
const normalizedStart = computed(() => wallTime(start.value))
const normalizedEnd = computed(() => wallTime(end.value))
const upload = computed(() => {
  if (!file.value || !start.value || !end.value || normalizedStart.value > normalizedEnd.value) return null
  return { file: file.value, line_id: props.config.id, start: normalizedStart.value, end: normalizedEnd.value, revision: props.config.revision }
})

function clearPreview() {
  uploadController?.abort()
  if (preview.value && !publishing.value) void lineUsageAPI.discard(previewOwner, preview.value.upload_id)
  preview.value = null
  confirmed.value = false
  page.value = 1
  error.value = ''
}
watch([start, end, file, () => props.config.id, () => props.config.revision, () => props.user.id], clearPreview, { flush: 'sync' })
onBeforeUnmount(clearPreview)

function pick(event: Event) {
  const input = event.target as HTMLInputElement
  const selected = input.files?.[0]
  input.value = ''
  if (!selected) return
  file.value = null
  if (!/\.csv$/i.test(selected.name) || !selected.size) {
    error.value = t('dedicatedLine.usage.invalidFile')
    return
  }
  file.value = selected
  const range = /^usage-logs-(\d{4})(\d{2})(\d{2})-(\d{4})(\d{2})(\d{2})/i.exec(selected.name)
  if (range) {
    start.value = `${range[1]}-${range[2]}-${range[3]}T00:00:00`
    end.value = `${range[4]}-${range[5]}-${range[6]}T23:59:59`
  }
}

function close() {
  emit('close')
}

async function inspect() {
  const data = upload.value
  if (!data || busy.value) return
  busy.value = true
  error.value = ''
  const owner = props.user.id
  const controller = new AbortController()
  uploadController = controller
  const update = (value: number) => {
    percent.value = value
    progressText.value = t('dedicatedLine.usage.uploading', { percent: value })
  }
  update(0)
  try {
    const result = await lineUsageAPI.preview(owner, data, update, controller.signal)
    if (data === upload.value && !controller.signal.aborted) {
      previewOwner = owner
      preview.value = result
    } else {
      void lineUsageAPI.discard(owner, result.upload_id)
    }
  } catch (e) {
    if (!controller.signal.aborted) error.value = (e as Error).message || t('dedicatedLine.failed')
  } finally {
    uploadController = undefined
    busy.value = false
  }
}

async function publish() {
  if (!confirmed.value || !preview.value || !upload.value || busy.value) return
  const total = preview.value.count
  const email = props.user.email
  publishing.value = true
  percent.value = null
  progressText.value = t('dedicatedLine.usage.queued')
  busy.value = true
  error.value = ''
  try {
    const batch = await lineUsageAPI.publish(props.user.id, upload.value, preview.value, job => {
      if (job.state !== 'writing') return
      percent.value = Math.min(99, Math.floor(job.processed * 100 / total))
      progressText.value = t('dedicatedLine.usage.writing', {
        count: job.processed.toLocaleString(), total: total.toLocaleString()
      })
    })
    app.showSuccess(t('dedicatedLine.usage.success', { count: batch.count, email }))
    preview.value = null
    if (byRecords.value) emit('published')
    emit('close')
  } catch (e) {
    error.value = (e as Error).message || t('dedicatedLine.failed')
    if (!preview.value) app.showError(error.value)
    preview.value = null
    confirmed.value = false
    page.value = 1
  } finally {
    publishing.value = false
    busy.value = false
  }
}
</script>
