<template>
  <section v-if="line" class="card p-5" aria-labelledby="line-heading">
    <div class="flex flex-wrap items-center justify-between gap-3">
      <div class="min-w-0">
        <div class="flex flex-wrap items-center gap-2">
          <h2 id="line-heading" class="font-semibold text-gray-900 dark:text-white">{{ t('dedicatedLine.title') }}</h2>
          <span class="rounded-md bg-primary-50 px-2 py-1 text-xs text-primary-700 dark:bg-primary-500/10 dark:text-primary-300">{{ t('dedicatedLine.independent') }}</span>
        </div>
        <p class="mt-1 break-all text-sm text-gray-500 dark:text-gray-400">{{ line.name }} · Key ••••{{ line.key_tail }}</p>
      </div>
      <div class="flex flex-wrap items-center gap-2">
        <button class="btn btn-secondary btn-sm" :disabled="busy" @click="refresh">
          <Icon name="refresh" size="sm" class="mr-1.5" :class="{ 'animate-spin': busy }" />
          {{ t('common.refresh') }}
        </button>
        <button class="btn btn-secondary btn-sm" @click="historyOpen = true">
          <Icon name="document" size="sm" class="mr-1.5" />{{ t('dedicatedLine.usage.history') }}
        </button>
      </div>
    </div>
    <p v-if="line.failed || reloadFailed" class="mt-4 text-sm text-amber-700 dark:text-amber-300" role="status">
      {{ t(line.quota ? 'dedicatedLine.stale' : 'dedicatedLine.unavailable') }}
    </p>
    <template v-if="line.quota">
      <dl class="my-4 grid grid-cols-2 items-end gap-4 text-sm text-gray-500 dark:text-gray-400 sm:grid-cols-3">
        <div class="col-span-2 sm:col-span-1">
          <dt>{{ t('dedicatedLine.remaining') }}</dt>
          <dd class="mt-1 break-all text-2xl font-semibold tabular-nums text-primary-600 dark:text-primary-400">
            {{ line.quota.unlimited ? t('dedicatedLine.unlimited') : lineMoney(line.quota.remaining) }}
          </dd>
        </div>
        <div>
          <dt>{{ t('dedicatedLine.used') }}</dt>
          <dd class="mt-1 break-all text-lg font-semibold tabular-nums text-gray-900 dark:text-white">{{ lineMoney(line.quota.used) }}</dd>
        </div>
        <div>
          <dt>{{ t('dedicatedLine.total') }}</dt>
          <dd class="mt-1 break-all text-lg font-semibold tabular-nums text-gray-900 dark:text-white">{{ line.quota.unlimited ? t('dedicatedLine.unlimited') : lineMoney(line.quota.total) }}</dd>
        </div>
      </dl>
      <div v-if="percentage !== null" class="mb-3 flex items-center gap-3 text-xs text-gray-500 dark:text-gray-400">
        <div class="h-2 flex-1 overflow-hidden rounded-full bg-gray-100 dark:bg-dark-700">
          <div class="h-full rounded-full" :class="percentage >= 100 ? 'bg-amber-500' : 'bg-primary-500'" :style="{ width: percentage + '%' }"></div>
        </div>
        {{ t('dedicatedLine.used') }} {{ percentage }}%
      </div>
    </template>
    <p v-if="line.checked_at" class="text-xs text-gray-500 dark:text-gray-400">{{ t('dedicatedLine.updated', { time: formatDateTime(line.checked_at) }) }}</p>
    <div class="mt-4 flex flex-wrap items-center justify-between gap-3 border-t border-gray-100 pt-4 dark:border-dark-700">
      <div class="space-y-1 text-sm text-gray-600 dark:text-gray-300">
        <p>{{ t('dedicatedLine.wallet', { amount: lineMoney(line.balance) }) }}</p>
        <p v-if="line.latest" role="status" class="text-xs" :class="pending ? 'text-amber-700 dark:text-amber-300' : 'text-gray-500 dark:text-gray-400'">
          {{ t('dedicatedLine.' + line.latest.status, { amount: lineMoney(line.latest.amount) }) }}
        </p>
      </div>
      <button class="btn btn-primary btn-sm" :disabled="busy || pending || reloadFailed || Number(line.balance) <= 0" @click="confirming = true">
        {{ t(pending ? 'dedicatedLine.waiting' : 'dedicatedLine.transfer') }}
      </button>
    </div>
    <DedicatedLineUsageHistory v-if="historyOpen" :key="line.revision" :line="line" @close="historyOpen = false" />
    <ConfirmDialog :show="confirming" :title="t('dedicatedLine.transfer')" :confirm-text="t('dedicatedLine.submit')"
      :message="t('dedicatedLine.confirm', { amount: lineMoney(line.balance), name: line.name, tail: line.key_tail })"
      @cancel="confirming = false" @confirm="submit" />
  </section>
  <div v-else-if="reloadFailed" class="flex flex-wrap items-center gap-2 text-sm text-gray-500" role="status">
    {{ t('dedicatedLine.dashboardError') }}
    <button class="btn btn-secondary btn-sm" :disabled="busy" @click="refresh">{{ t('common.refresh') }}</button>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { dedicatedLineAPI, lineMoney, type MyLine } from '@/api/dedicatedLine'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import DedicatedLineUsageHistory from './DedicatedLineUsageHistory.vue'
import Icon from '@/components/icons/Icon.vue'
import { useAuthStore } from '@/stores/auth'
import { useAppStore } from '@/stores/app'
import { formatDateTime } from '@/utils/format'

const { t } = useI18n()
const auth = useAuthStore()
const app = useAppStore()
const line = ref<MyLine | null>(null)
const busy = ref(false)
const confirming = ref(false)
const historyOpen = ref(false)
const reloadFailed = ref(false)
const pending = computed(() => line.value?.latest?.status === 'pending')
const percentage = computed(() => {
  const quota = line.value?.quota
  if (!quota || quota.unlimited || Number(quota.total) <= 0) return null
  return Math.min(100, Math.round(Number(quota.used) / Number(quota.total) * 10000) / 100)
})

async function load() {
  try {
    line.value = await dedicatedLineAPI.mine()
    reloadFailed.value = false
  } catch {
    reloadFailed.value = true
  }
}

async function refresh() {
  if (busy.value) return
  busy.value = true
  await load()
  busy.value = false
}

async function submit() {
  if (!line.value || busy.value || pending.value || !confirming.value) return
  confirming.value = false
  busy.value = true
  try {
    await dedicatedLineAPI.transfer(line.value)
    app.showSuccess(t('dedicatedLine.submitted'))
  } catch (e) {
    app.showError((e as Error).message || t('dedicatedLine.failed'))
  } finally {
    const [, wallet] = await Promise.allSettled([load(), auth.refreshUser()])
    if (wallet.status === 'rejected') app.showError(t('dedicatedLine.dashboardError'))
    busy.value = false
  }
}

onMounted(refresh)
watch(() => auth.user, () => {
  // Keep the confirmed snapshot fixed while the dialog is open. The server
  // rejects a changed balance or line revision before reserving funds.
  if (line.value && !confirming.value && !document.hidden) void refresh()
})
</script>
