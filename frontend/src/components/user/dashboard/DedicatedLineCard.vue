<template>
  <section v-for="line in lines" :key="line.id" class="card p-5" :aria-labelledby="'line-heading-' + line.id">
    <div class="flex flex-wrap items-center justify-between gap-3">
      <div class="min-w-0" :class="{ 'flex-[1_1_7rem]': line.billing_mode === 'runpay' }">
        <div class="flex flex-wrap items-center gap-2">
          <h2 :id="'line-heading-' + line.id" class="font-semibold text-gray-900 dark:text-white">{{ t(line.billing_mode === 'runpay' ? 'dedicatedLine.runpay' : 'dedicatedLine.title') }}</h2>
          <span v-if="line.billing_mode === 'runpay'" class="rounded-md bg-primary-50 px-2 py-1 text-xs text-primary-700 dark:bg-primary-500/10 dark:text-primary-300">{{ t(`dedicatedLine.${line.settlement_cycle}`) }}</span>
          <span v-else class="rounded-md bg-primary-50 px-2 py-1 text-xs text-primary-700 dark:bg-primary-500/10 dark:text-primary-300">{{ t('dedicatedLine.independent') }}</span>
        </div>
        <p class="mt-1 break-all text-sm text-gray-500 dark:text-gray-400">{{ line.name }}<template v-if="line.key_tail"> · <span class="whitespace-nowrap">Key ••••{{ line.key_tail }}</span></template></p>
      </div>
      <button v-if="line.billing_mode === 'runpay'" type="button" aria-haspopup="dialog" @click="billSource = line"
        class="ml-auto flex flex-col items-end gap-1 rounded-lg text-sm text-gray-600 hover:text-primary-600 focus-visible:ring-2 focus-visible:ring-primary-500 dark:text-gray-300 dark:hover:text-primary-400 sm:flex-row sm:items-center sm:gap-2">
        {{ t('dedicatedLine.runpayTitle') }}
        <span class="flex items-center gap-1" role="status">
          <span v-if="line.unpaidPeriods != null" class="badge tabular-nums" :class="line.unpaidPeriods > 0 ? 'badge-warning' : 'badge-gray'">
            {{ t('dedicatedLine.unpaidPeriods', { count: line.unpaidPeriods }) }}
          </span>
          <span v-else class="text-gray-500">{{ busy ? t('common.loading') : '—' }}</span>
          <Icon name="chevronRight" size="sm" />
        </span>
      </button>
      <div class="flex flex-wrap items-center gap-2 sm:ml-auto sm:justify-end" :class="{ 'basis-full justify-end sm:basis-auto': line.billing_mode === 'runpay' }">
        <button class="btn btn-secondary btn-sm" :disabled="busy" @click="refresh">
          <Icon name="refresh" size="sm" class="mr-1.5" :class="{ 'animate-spin': busy }" />
          {{ t('common.refresh') }}
        </button>
        <button class="btn btn-secondary btn-sm" @click="historyLine = line">
          <Icon name="document" size="sm" class="mr-1.5" />{{ t('dedicatedLine.usage.history') }}
        </button>
      </div>
    </div>
    <DedicatedLineModelPrices v-if="line.model_prices?.length" :prices="line.model_prices" />
    <p v-if="line.failed || reloadFailed" class="mt-4 text-sm text-amber-700 dark:text-amber-300" role="status">
      {{ t(line.checked_at || line.quota ? 'dedicatedLine.stale' : 'dedicatedLine.unavailable') }}
    </p>
    <template v-if="line.billing_mode === 'runpay'">
      <dl class="my-4 grid grid-cols-1 items-end gap-4 text-sm text-gray-500 dark:text-gray-400 sm:grid-cols-3">
        <div v-if="line.settlement_method === 'records'">
          <dt>{{ t('dedicatedLine.models.method') }}</dt>
          <dd class="mt-1 text-lg font-semibold text-gray-900 dark:text-white">{{ t('dedicatedLine.models.byRecords') }}</dd>
        </div>
        <div v-else>
          <dt>{{ t('dedicatedLine.unitPrice') }}</dt>
          <dd class="mt-1 break-all text-lg font-semibold tabular-nums text-gray-900 dark:text-white">{{ lineMoney(line.sale_price) }}</dd>
        </div>
        <div>
          <dt>{{ t(line.settlement_cycle === 'weekly' ? 'dedicatedLine.usedThisWeek' : 'dedicatedLine.usedToday') }}</dt>
          <dd class="mt-1 break-all text-lg font-semibold tabular-nums text-gray-900 dark:text-white">{{ line.used_amount == null ? '—' : lineMoney(line.used_amount) }}</dd>
        </div>
        <div v-if="line.settlement_method === 'records'">
          <dt>{{ t(line.settlement_cycle === 'weekly' ? 'dedicatedLine.models.weekCalls' : 'dedicatedLine.models.dayCalls') }}</dt>
          <dd class="mt-1 break-all text-lg font-semibold tabular-nums text-gray-900 dark:text-white">{{ line.usage_count?.toLocaleString() ?? '—' }}</dd>
        </div>
        <div v-else>
          <dt :title="t('dedicatedLine.generatedCountHint')">{{ t(line.settlement_cycle === 'weekly' ? 'dedicatedLine.generatedThisWeek' : 'dedicatedLine.generatedToday') }}</dt>
          <dd class="mt-1 break-all text-lg font-semibold tabular-nums text-gray-900 dark:text-white">{{ line.generated_count == null ? '—' : lineUnits(line.generated_count) }}</dd>
        </div>
      </dl>
      <p v-if="line.checked_at" class="mt-2 text-xs text-gray-500 dark:text-gray-400">{{ t('dedicatedLine.updated', { time: formatDateTime(line.checked_at) }) }}</p>
      <p v-else-if="line.used_amount == null && !line.failed && !reloadFailed" class="text-xs text-gray-500 dark:text-gray-400">{{ t('dedicatedLine.periodPending') }}</p>
    </template>
    <template v-else>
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
      <div v-if="percentage(line) !== null" class="mb-3 flex items-center gap-3 text-xs text-gray-500 dark:text-gray-400">
        <div class="h-2 flex-1 overflow-hidden rounded-full bg-gray-100 dark:bg-dark-700">
          <div class="h-full rounded-full" :class="percentage(line)! >= 100 ? 'bg-amber-500' : 'bg-primary-500'" :style="{ width: percentage(line) + '%' }"></div>
        </div>
        {{ t('dedicatedLine.used') }} {{ percentage(line) }}%
      </div>
    </template>
    <dl class="grid grid-cols-2 gap-4 text-sm text-gray-500 dark:text-gray-400">
      <div>
        <dt>{{ t('dedicatedLine.unitPrice') }}</dt>
        <dd class="mt-1 break-all text-lg font-semibold tabular-nums text-gray-900 dark:text-white">{{ lineMoney(line.sale_price) }}</dd>
      </div>
      <div>
        <dt :title="t('dedicatedLine.estimatedHint')">{{ t('dedicatedLine.estimatedCount') }}</dt>
        <dd class="mt-1 break-all text-lg font-semibold tabular-nums text-gray-900 dark:text-white">
          {{ line.quota?.unlimited ? t('dedicatedLine.unlimited') : line.estimated_count == null ? t('dedicatedLine.estimatedUnavailable') : lineUnits(line.estimated_count) }}
        </dd>
      </div>
    </dl>
    <p v-if="line.checked_at" class="text-xs text-gray-500 dark:text-gray-400">{{ t('dedicatedLine.updated', { time: formatDateTime(line.checked_at) }) }}</p>
    <div class="mt-4 flex flex-wrap items-center justify-between gap-3 border-t border-gray-100 pt-4 dark:border-dark-700">
      <div class="space-y-1 text-sm text-gray-600 dark:text-gray-300">
        <p>{{ t('dedicatedLine.wallet', { amount: lineMoney(line.balance ?? '0') }) }}</p>
        <p v-if="line.latest" role="status" class="text-xs" :class="line.latest.status === 'pending' ? 'text-amber-700 dark:text-amber-300' : 'text-gray-500 dark:text-gray-400'">
          {{ t('dedicatedLine.' + line.latest.status, { amount: lineMoney(line.latest.amount) }) }}
        </p>
      </div>
      <button class="btn btn-primary btn-sm" :disabled="busy || anyPending || reloadFailed || Number(line.balance) <= 0" @click="transferLine = line">
        {{ t(anyPending ? 'dedicatedLine.waiting' : 'dedicatedLine.transfer') }}
      </button>
    </div>
    </template>
  </section>
  <section v-for="previous in billingSummary?.previous_keys" :key="'previous-' + previous.anchor_bill_id"
    class="card flex flex-wrap items-center justify-between gap-3 p-5 text-sm">
    <div class="min-w-0 break-all">
      <span class="mr-2 font-medium">{{ t('dedicatedLine.previousRunpay') }}</span>
      <span class="text-gray-500 dark:text-gray-400">{{ previous.name }} · Key ••••{{ previous.key_tail }}</span>
    </div>
    <button type="button" aria-haspopup="dialog" class="flex items-center gap-1 rounded-lg hover:text-primary-600 focus-visible:ring-2 focus-visible:ring-primary-500" @click="billSource = previous">
      <span class="badge badge-warning tabular-nums">{{ t('dedicatedLine.unpaidPeriods', { count: previous.unpaid_periods }) }}</span>
      <Icon name="chevronRight" size="sm" />
    </button>
  </section>
  <div v-if="(!lines.length && reloadFailed) || billingFailed" class="flex flex-wrap items-center gap-2 text-sm text-gray-500" role="status">
    {{ t('dedicatedLine.dashboardError') }}
    <button class="btn btn-secondary btn-sm" :disabled="busy" @click="refresh">{{ t('common.refresh') }}</button>
  </div>
  <DedicatedLineBillHistory v-if="billSource" :source="billSource" @close="billSource = null" @unpaid="syncUnpaidCount" />
  <DedicatedLineUsageHistory v-if="historyLine" :key="historyLine.id + '-' + historyLine.revision" :line="historyLine" @close="historyLine = null" />
  <ConfirmDialog :show="!!transferLine" :title="t('dedicatedLine.transfer')" :confirm-text="t('dedicatedLine.submit')"
    :message="transferLine ? t('dedicatedLine.confirm', { amount: lineMoney(transferLine.balance ?? '0'), name: transferLine.name, tail: transferLine.key_tail }) : ''"
    @cancel="transferLine = null" @confirm="submit" />
</template>

<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { dedicatedLineAPI, lineMoney, lineUnits, type DedicatedLineBillingSummary, type MyLine, type MyRunpayBillSource } from '@/api/dedicatedLine'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import DedicatedLineBillHistory from './DedicatedLineBillHistory.vue'
import DedicatedLineModelPrices from '@/components/common/DedicatedLineModelPrices.vue'
import DedicatedLineUsageHistory from './DedicatedLineUsageHistory.vue'
import Icon from '@/components/icons/Icon.vue'
import { useAuthStore } from '@/stores/auth'
import { useAppStore } from '@/stores/app'
import { formatDateTime } from '@/utils/format'

const { t } = useI18n()
const auth = useAuthStore()
const app = useAppStore()
const bindings = ref<MyLine[]>([])
const billingSummary = ref<DedicatedLineBillingSummary>()
const billingFailed = ref(false)
const lines = computed(() => bindings.value.map(line => {
  const count = billingSummary.value?.by_line?.[line.id]
  return { ...line, unpaidPeriods: count?.revision === line.revision ? count?.unpaid_periods : undefined }
}))
const busy = ref(false)
const transferLine = ref<MyLine | null>(null)
const billSource = ref<MyRunpayBillSource | null>(null)
const historyLine = ref<MyLine | null>(null)
const reloadFailed = ref(false)
const anyPending = computed(() => lines.value.some(line => line.latest?.status === 'pending'))

function percentage(line: MyLine) {
  const quota = line.quota
  if (!quota || quota.unlimited || Number(quota.total) <= 0) return null
  return Math.min(100, Math.round(Number(quota.used) / Number(quota.total) * 10000) / 100)
}

async function load() {
  try {
    bindings.value = await dedicatedLineAPI.mine()
    if (historyLine.value && !bindings.value.some(line => line.id === historyLine.value?.id && line.revision === historyLine.value.revision)) {
      historyLine.value = null
    }
    reloadFailed.value = false
  } catch {
    reloadFailed.value = true
  }
  // Refreshing usage can close a billing period. Read its counts afterwards.
  await loadBillingSummary()
}

async function loadBillingSummary() {
  try {
    billingSummary.value = await dedicatedLineAPI.billingSummary()
    billingFailed.value = false
  } catch {
    billingSummary.value = undefined
    billingFailed.value = true
  }
}

function syncUnpaidCount(count: number) {
  const source = billSource.value
  if (!source || busy.value) return
  const current = 'anchor_bill_id' in source
    ? billingSummary.value?.previous_keys?.find(key => key.anchor_bill_id === source.anchor_bill_id)?.unpaid_periods
    : lines.value.find(line => line.id === source.id && line.revision === source.revision)?.unpaidPeriods
  if (current !== count) void loadBillingSummary()
}

async function refresh() {
  if (busy.value) return
  busy.value = true
  await load()
  busy.value = false
}

async function submit() {
  const line = transferLine.value
  if (!line || busy.value || anyPending.value) return
  transferLine.value = null
  busy.value = true
  try {
    await dedicatedLineAPI.transfer(line)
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
  if ((lines.value.length || billingSummary.value?.previous_keys?.length) && !transferLine.value && !billSource.value && !document.hidden) void refresh()
})
</script>
