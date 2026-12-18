<template>
  <BaseDialog show width="extra-wide" :title="t('dedicatedLine.usage.title')" @close="emit('close')">
    <div class="space-y-4 text-sm text-gray-700 dark:text-gray-200">
      <div class="flex flex-wrap items-center justify-between gap-3">
        <div class="min-w-0">
          <p class="break-all font-medium">{{ line.name }} · Key ••••{{ line.key_tail }}</p>
          <p class="mt-1 text-xs text-gray-500 dark:text-gray-400">{{ t('dedicatedLine.usage.historyHint') }}</p>
        </div>
        <button class="btn btn-secondary btn-sm" :disabled="busy" @click="loadBatches">
          <Icon name="refresh" size="sm" class="mr-1.5" :class="{ 'animate-spin': busy }" />
          {{ t('common.refresh') }}
        </button>
      </div>
      <template v-if="batches.length">
        <label class="block space-y-1">
          <span class="font-medium">{{ t('dedicatedLine.usage.period') }}</span>
          <select v-model="selected" class="input tabular-nums" :disabled="busy" @change="loadPage(1)">
            <option v-for="batch in batches" :key="batch.id" :value="batch.id">
              {{ batch.line_name }} · {{ batch.start }} — {{ batch.end }} · {{ t('dedicatedLine.usage.count', { count: batch.count.toLocaleString() }) }} · #{{ batch.id }}
            </option>
          </select>
        </label>
        <div v-if="current" class="flex flex-wrap justify-between gap-2 text-xs text-gray-500 dark:text-gray-400">
          <span class="break-all">{{ t('dedicatedLine.usage.token') }} {{ current.token_name }}</span>
          <span>{{ t('dedicatedLine.usage.published', { time: formatDateTime(current.imported_at) }) }}</span>
        </div>
      </template>
      <p v-if="busy" role="status" class="py-10 text-center text-gray-500">{{ t('common.loading') }}</p>
      <p v-else-if="error" role="alert" class="py-6 text-center text-red-600 dark:text-red-400">{{ error }}</p>
      <DedicatedLineUsageTable v-else-if="current && rows.length" :key="selected + '-' + page" :rows="rows" :total="current.count"
        :page="page" :page-size="pageSize" @page="loadPage" />
      <div v-else class="rounded-xl border border-dashed border-gray-200 px-4 py-12 text-center dark:border-dark-700">
        <Icon name="document" size="lg" class="mx-auto mb-2 text-gray-400" />
        <p class="font-medium">{{ t('dedicatedLine.usage.empty') }}</p>
        <p class="mt-1 text-xs text-gray-500 dark:text-gray-400">{{ t('dedicatedLine.usage.emptyHint') }}</p>
      </div>
    </div>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, onMounted, ref, shallowRef } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import DedicatedLineUsageTable from '@/components/common/DedicatedLineUsageTable.vue'
import Icon from '@/components/icons/Icon.vue'
import type { MyLine } from '@/api/dedicatedLine'
import { lineUsageAPI, type LineUsageBatch, type LineUsageRecord } from '@/api/dedicatedLineUsage'
import { formatDateTime } from '@/utils/format'

const props = defineProps<{ line: MyLine }>()
const emit = defineEmits<{ close: [] }>()
const { t } = useI18n()
const batches = shallowRef<LineUsageBatch[]>([])
const selected = ref<number>()
const current = computed(() => batches.value.find(batch => batch.id === selected.value))
const rows = shallowRef<LineUsageRecord[]>([])
const pageSize = 20
const page = ref(1)
const busy = ref(false)
const error = ref('')

async function loadBatches() {
  if (busy.value) return
  busy.value = true
  error.value = ''
  rows.value = []
  try {
    batches.value = (await lineUsageAPI.batches()).filter(batch => batch.line_id === props.line.id)
    selected.value = batches.value[0]?.id
    if (selected.value) await loadPage(1)
  } catch {
    batches.value = []
    error.value = t('dedicatedLine.loadFailed')
  } finally {
    busy.value = false
  }
}

async function loadPage(next: number) {
  if (!selected.value) return
  busy.value = true
  error.value = ''
  rows.value = []
  try {
    const result = await lineUsageAPI.records(selected.value, next, pageSize)
    rows.value = result.items
    page.value = result.page
  } catch {
    error.value = t('dedicatedLine.loadFailed')
  } finally {
    busy.value = false
  }
}

onMounted(loadBatches)
</script>
