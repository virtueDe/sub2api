<template>
  <BaseDialog show width="wide" :title="t('dedicatedLine.queue')" @close="close">
    <div class="space-y-4 text-sm text-gray-700 dark:text-gray-200">
      <div class="flex items-center justify-between gap-3">
        <p class="text-gray-500 dark:text-gray-400">{{ t('dedicatedLine.manual') }}</p>
        <button class="btn btn-secondary btn-sm shrink-0" :disabled="busy" @click="load">{{ t('common.refresh') }}</button>
      </div>
      <p v-if="error" class="py-4 text-center text-red-500" role="alert">{{ error }}</p>
      <p v-else-if="busy && !rows.length" class="py-4 text-center">{{ t('common.loading') }}</p>
      <p v-else-if="!rows.length" class="py-6 text-center text-gray-500 dark:text-gray-400">{{ t('dedicatedLine.empty') }}</p>
      <article v-for="row in rows" :key="row.id" class="rounded-xl border border-gray-200 p-4 dark:border-dark-700">
        <div class="flex flex-wrap justify-between gap-3">
          <div class="min-w-0">
            <div class="break-all font-medium">#{{ row.id }} · {{ row.email }} (ID {{ row.user_id }})</div>
            <p class="mt-1 break-all text-gray-500 dark:text-gray-400">{{ row.name }} · Key ••••{{ row.key_tail }}</p>
            <p class="mt-1 text-xs text-gray-500 dark:text-gray-400">{{ formatDateTime(row.created_at) }}</p>
          </div>
          <div class="space-y-1 text-left sm:text-right">
            <p>{{ t('dedicatedLine.frozen') }} <b>{{ lineMoney(row.amount) }}</b></p>
            <p class="text-primary-700 dark:text-primary-300">{{ t('dedicatedLine.credit') }} <b>{{ lineCreditUSD(row.cost_units) }} USD</b></p>
            <p class="text-xs text-gray-500 dark:text-gray-400">{{ t('dedicatedLine.rawUnits', { units: lineUnits(row.cost_units) }) }}</p>
          </div>
        </div>
        <div class="mt-3 flex flex-wrap justify-end gap-2">
          <button class="btn btn-secondary btn-sm" :disabled="busy" @click="choose(row, 'return')">{{ t('dedicatedLine.refund') }}</button>
          <button class="btn btn-primary btn-sm" :disabled="busy" @click="choose(row, 'complete')">{{ t('dedicatedLine.complete') }}</button>
        </div>
      </article>
    </div>
  </BaseDialog>
  <ConfirmDialog v-if="selected" show :title="t(action === 'complete' ? 'dedicatedLine.complete' : 'dedicatedLine.refund')"
    :message="t(action === 'complete' ? 'dedicatedLine.confirmComplete' : 'dedicatedLine.confirmReturn', {
      id: selected.id, email: selected.email, tail: selected.key_tail,
      units: lineUnits(selected.cost_units), creditUSD: lineCreditUSD(selected.cost_units), amount: lineMoney(selected.amount)
    })" :danger="true" @cancel="selected = null" @confirm="resolve" />
</template>

<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { dedicatedLineAPI, lineCreditUSD, lineMoney, lineUnits, type PendingLineTransfer } from '@/api/dedicatedLine'
import BaseDialog from '@/components/common/BaseDialog.vue'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import { useAppStore } from '@/stores/app'
import { formatDateTime } from '@/utils/format'

const emit = defineEmits<{ close: []; changed: [] }>()
const { t } = useI18n()
const app = useAppStore()
const rows = ref<PendingLineTransfer[]>([])
const selected = ref<PendingLineTransfer | null>(null)
const action = ref<'complete' | 'return'>('complete')
const busy = ref(false)
const error = ref('')

function close() {
  if (!busy.value && !selected.value) emit('close')
}

async function load() {
  busy.value = true
  error.value = ''
  try {
    rows.value = await dedicatedLineAPI.pending()
  } catch {
    rows.value = []
    error.value = t('dedicatedLine.loadFailed')
  } finally {
    busy.value = false
  }
}

function choose(row: PendingLineTransfer, next: typeof action.value) {
  selected.value = row
  action.value = next
}

async function resolve() {
  if (busy.value || !selected.value) return
  const id = selected.value.id
  selected.value = null
  busy.value = true
  try {
    await dedicatedLineAPI.resolve(id, action.value)
    app.showSuccess(t('common.saved'))
    emit('changed')
  } catch (e) {
    app.showError((e as Error).message || t('dedicatedLine.failed'))
  } finally {
    await load()
  }
}

onMounted(load)
</script>
