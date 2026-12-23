<template>
  <DedicatedLineUsageImport v-if="importing && selectedLine" :user="user" :config="selectedLine" @close="importing = false" />
  <BaseDialog v-else show :title="t('dedicatedLine.config')" @close="close">
    <div class="space-y-4 text-sm text-gray-700 dark:text-gray-200">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <span class="break-all font-medium">{{ user.email }} · ID {{ user.id }}</span>
        <button v-if="!editing" class="btn btn-primary btn-sm" :disabled="busy" @click="editLine(null)">
          <Icon name="plus" size="sm" class="mr-1.5" />{{ t('dedicatedLine.addLine') }}
        </button>
      </div>
      <p v-if="!loaded">{{ t('common.loading') }}</p>
      <template v-else-if="!editing">
        <p v-if="!lines.length" class="rounded-lg border border-dashed border-gray-200 p-6 text-center text-gray-500 dark:border-dark-700">
          {{ t('dedicatedLine.noLines') }}
        </p>
        <div v-else class="space-y-2">
          <article v-for="line in lines" :key="line.id" class="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-gray-200 p-3 dark:border-dark-700">
            <div class="min-w-0">
              <p class="break-all font-medium">{{ line.name }} · ••••{{ line.key_tail }}</p>
              <p class="mt-1 text-xs text-gray-500 dark:text-gray-400">{{ line.endpoint }}</p>
              <span class="mt-2 inline-block badge badge-gray">{{ t(line.billing_mode === 'runpay' ? 'dedicatedLine.runpay' : 'dedicatedLine.quota') }}<template v-if="line.billing_mode === 'runpay'"> · {{ t(`dedicatedLine.${line.settlement_cycle}`) }}</template></span>
              <span class="mt-2 inline-block badge" :class="line.enabled ? 'badge-success' : 'badge-gray'">
                {{ t(line.enabled ? 'dedicatedLine.enabled' : 'dedicatedLine.disabled') }}
              </span>
            </div>
            <div class="flex flex-wrap gap-2">
              <button v-if="line.enabled" class="btn btn-secondary btn-sm" :disabled="busy" @click="openImport(line)">
                <Icon name="upload" size="sm" class="mr-1.5" />{{ t('dedicatedLine.usage.importTitle') }}
              </button>
              <button class="btn btn-secondary btn-sm" :disabled="busy" @click="editLine(line)">{{ t('common.edit') }}</button>
            </div>
          </article>
        </div>
        <section class="space-y-3 rounded-xl border border-gray-200 p-4 dark:border-dark-700">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <h3 class="font-semibold">{{ t('dedicatedLine.bills.title') }}</h3>
            <span class="text-xs text-gray-500 dark:text-gray-400">{{ t('dedicatedLine.bills.total', { count: bills.total }) }}</span>
          </div>
          <p v-if="billError" role="alert" class="text-sm text-red-600 dark:text-red-400">{{ billError }}</p>
          <p v-else-if="!bills.items.length" class="text-sm text-gray-500 dark:text-gray-400">{{ t('dedicatedLine.bills.empty') }}</p>
          <div v-else class="overflow-x-auto">
            <table class="min-w-full text-left text-xs">
              <thead class="text-gray-500 dark:text-gray-400">
                <tr><th class="px-2 py-2">{{ t('dedicatedLine.bills.key') }}</th><th class="px-2 py-2">{{ t('dedicatedLine.bills.period') }}</th><th class="px-2 py-2">{{ t('dedicatedLine.bills.amount') }}</th><th class="px-2 py-2">{{ t('dedicatedLine.bills.status') }}</th><th class="px-2 py-2"></th></tr>
              </thead>
              <tbody>
                <tr v-for="bill in bills.items" :key="bill.id" class="border-t border-gray-100 dark:border-dark-700">
                  <td class="px-2 py-2">{{ bill.line_name }} · ••••{{ bill.key_tail }}</td>
                  <td class="whitespace-nowrap px-2 py-2">{{ formatBillPeriod(bill.period_start, bill.period_end) }}</td>
                  <td class="whitespace-nowrap px-2 py-2">{{ lineMoney(bill.amount) }}</td>
                  <td class="whitespace-nowrap px-2 py-2">
                    <span class="badge" :class="bill.status === 'paid' ? 'badge-success' : 'badge-warning'">{{ t(`dedicatedLine.bills.${bill.status}`) }}</span>
                    <span v-if="bill.review_required" class="ml-1 badge badge-warning">{{ t('dedicatedLine.bills.review') }}</span>
                  </td>
                  <td class="whitespace-nowrap px-2 py-2 text-right">
                    <button v-if="bill.status === 'unpaid'" class="btn btn-primary btn-xs" :disabled="busy" @click="billToSettle = bill">{{ t('dedicatedLine.bills.markPaid') }}</button>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
          <div v-if="billPageCount > 1" class="flex items-center justify-end gap-2">
            <button class="btn btn-secondary btn-xs" :disabled="billPage <= 1 || billLoading" @click="changeBillPage(-1)">{{ t('dedicatedLine.bills.previous') }}</button>
            <span class="text-xs text-gray-500">{{ billPage }} / {{ billPageCount }}</span>
            <button class="btn btn-secondary btn-xs" :disabled="billPage >= billPageCount || billLoading" @click="changeBillPage(1)">{{ t('dedicatedLine.bills.next') }}</button>
          </div>
        </section>
      </template>
      <template v-else>
        <div class="flex flex-wrap items-center justify-between gap-2">
          <span class="font-medium">{{ selectedLine?.name || t('dedicatedLine.addLine') }}</span>
          <button v-if="selectedLine?.enabled" class="btn btn-secondary btn-sm" :disabled="busy || selectedLine.pending" @click="openImport(selectedLine)">
            <Icon name="upload" size="sm" class="mr-1.5" />{{ t('dedicatedLine.usage.importTitle') }}
          </button>
        </div>
        <p v-if="selectedLine?.pending" class="rounded-lg bg-amber-50 p-3 text-amber-800 dark:bg-amber-900/20 dark:text-amber-200">{{ t('dedicatedLine.locked') }}</p>
        <fieldset class="grid grid-cols-1 gap-4 sm:grid-cols-2" :disabled="busy || selectedLine?.pending">
          <label class="space-y-1 sm:col-span-2">{{ t('dedicatedLine.name') }}
            <input v-model.trim="draft.name" class="input" maxlength="80" />
          </label>
          <label class="space-y-1 sm:col-span-2">{{ t('dedicatedLine.endpoint') }}
            <input v-model.trim="draft.endpoint" class="input" type="url" placeholder="https://line.example.com" autocomplete="off" />
          </label>
          <p class="-mt-3 text-xs leading-5 text-gray-500 dark:text-gray-400 sm:col-span-2">{{ t('dedicatedLine.testDescription') }}</p>
          <label class="space-y-1 sm:col-span-2">{{ t('dedicatedLine.key') }}
            <input v-model.trim="draft.key" class="input" type="password" autocomplete="new-password"
              :placeholder="selectedLine ? t('dedicatedLine.keepKey', { tail: selectedLine.key_tail }) : ''" />
          </label>
          <label class="space-y-1">{{ t('dedicatedLine.cost') }}
            <input v-model.trim="draft.cost_price" class="input" inputmode="decimal" />
          </label>
          <label class="space-y-1">{{ t('dedicatedLine.sale') }}
            <input v-model.trim="draft.sale_price" class="input" inputmode="decimal" />
          </label>
          <label class="space-y-1">{{ t('dedicatedLine.billingType') }}
            <select v-model="draft.billing_mode" class="input">
              <option value="quota">{{ t('dedicatedLine.quota') }}</option>
              <option value="runpay">{{ t('dedicatedLine.runpay') }}</option>
            </select>
          </label>
          <label v-if="draft.billing_mode === 'runpay'" class="space-y-1">{{ t('dedicatedLine.settlementCycle') }}
            <select v-model="draft.settlement_cycle" class="input">
              <option value="daily">{{ t('dedicatedLine.daily') }}</option>
              <option value="weekly">{{ t('dedicatedLine.weekly') }}</option>
            </select>
          </label>
        </fieldset>
        <p class="text-xs leading-5 text-gray-500 dark:text-gray-400">{{ t(draft.billing_mode === 'runpay' ? 'dedicatedLine.runpayTerms' : 'dedicatedLine.terms') }}</p>
        <div v-if="preview" class="rounded-xl bg-primary-50 p-4 dark:bg-primary-500/10" role="status">
          <div class="mb-2 font-medium text-primary-700 dark:text-primary-300">{{ t('dedicatedLine.testOk', { tail: preview.key_tail }) }}</div>
          <p v-if="preview.unlimited">{{ t('dedicatedLine.unlimited') }}</p>
          <div v-else class="flex flex-wrap justify-between gap-3">
            <div>{{ t('dedicatedLine.costLeft') }} <b>{{ lineMoney(preview.cost_remaining) }}</b></div>
            <div>{{ t('dedicatedLine.saleLeft') }} <b>{{ lineMoney(preview.remaining) }}</b></div>
          </div>
        </div>
      </template>
      <p v-if="error" role="alert" class="text-sm text-red-600 dark:text-red-400">{{ error }}</p>
    </div>
    <template #footer>
      <div class="flex flex-wrap items-center justify-end gap-2">
        <button v-if="editing" class="btn btn-secondary mr-auto" :disabled="busy" @click="editing = false; preview = null">{{ t('common.cancel') }}</button>
        <button v-if="selectedLine?.enabled && editing" class="btn btn-secondary" :disabled="busy || selectedLine.pending" @click="perform('disable')">{{ t('dedicatedLine.disable') }}</button>
        <button v-if="editing" class="btn btn-secondary" :disabled="busy || !valid" @click="perform('test')">{{ t('dedicatedLine.test') }}</button>
        <button v-if="editing" class="btn btn-primary" :disabled="busy || !preview || !valid" @click="perform('save')">{{ t(selectedLine?.enabled ? 'common.save' : 'dedicatedLine.enable') }}</button>
        <button v-else class="btn btn-secondary" :disabled="busy" @click="close">{{ t('common.close') }}</button>
      </div>
    </template>
  </BaseDialog>
  <ConfirmDialog :show="!!billToSettle" :title="t('dedicatedLine.bills.markPaid')" :confirm-text="t('dedicatedLine.bills.markPaid')"
    :message="billToSettle ? t('dedicatedLine.bills.confirmSettle', { amount: lineMoney(billToSettle.amount), period: formatBillPeriod(billToSettle.period_start, billToSettle.period_end) }) : ''"
    @cancel="billToSettle = null" @confirm="settleBill" />
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import Icon from '@/components/icons/Icon.vue'
import DedicatedLineUsageImport from './DedicatedLineUsageImport.vue'
import { dedicatedLineAPI, lineMoney, type DedicatedLineBill, type DedicatedLineBillPage, type LineConfig, type LineDraft, type LinePreview } from '@/api/dedicatedLine'
import type { AdminUser } from '@/types'
import { useAppStore } from '@/stores/app'

const props = defineProps<{ user: AdminUser }>()
const emit = defineEmits<{ close: [] }>()
const { t } = useI18n()
const app = useAppStore()
const lines = ref<LineConfig[]>([])
const selectedLine = ref<LineConfig | null>(null)
const importing = ref(false)
const editing = ref(false)
const draft = reactive<LineDraft>({ line_id: 0, name: t('dedicatedLine.defaultName'), endpoint: '', key: '', cost_price: '', sale_price: '', billing_mode: 'quota', settlement_cycle: 'daily', revision: 0 })
const preview = ref<LinePreview | null>(null)
const error = ref('')
const loaded = ref(false)
const busy = ref(false)
const bills = ref<DedicatedLineBillPage>({ items: [], total: 0, page: 1, page_size: 20 })
const billPage = ref(1)
const billLoading = ref(false)
const billError = ref('')
const billToSettle = ref<DedicatedLineBill | null>(null)
const billPageCount = computed(() => Math.max(1, Math.ceil(bills.value.total / bills.value.page_size)))
const valid = computed(() => loaded.value && editing.value && !selectedLine.value?.pending && draft.name && draft.endpoint &&
  (draft.key || selectedLine.value?.key_tail) && Number(draft.cost_price) > 0 && Number(draft.sale_price) > 0)

watch(draft, () => {
  preview.value = null
  error.value = ''
})

function close() {
  if (busy.value) return
  draft.key = ''
  emit('close')
}

function editLine(line: LineConfig | null) {
  selectedLine.value = line
  editing.value = true
  preview.value = null
  error.value = ''
  Object.assign(draft, line
    ? { line_id: line.id, name: line.name, endpoint: line.endpoint, key: '', cost_price: line.cost_price, sale_price: line.sale_price, billing_mode: line.billing_mode || 'quota', settlement_cycle: line.settlement_cycle || 'daily', revision: line.revision }
    : { line_id: 0, name: t('dedicatedLine.defaultName'), endpoint: '', key: '', cost_price: '', sale_price: '', billing_mode: 'quota', settlement_cycle: 'daily', revision: 0 })
}

function openImport(line: LineConfig) {
  selectedLine.value = line
  importing.value = true
}

onMounted(async () => {
  try {
    const [config] = await Promise.all([dedicatedLineAPI.config(props.user.id), loadBills()])
    lines.value = config
    loaded.value = true
  } catch {
    app.showError(t('dedicatedLine.loadFailed'))
    close()
  }
})

async function loadBills() {
  billLoading.value = true
  billError.value = ''
  try {
    bills.value = await dedicatedLineAPI.bills(props.user.id, billPage.value)
  } catch (e) {
    billError.value = (e as Error).message || t('dedicatedLine.bills.loadFailed')
  } finally {
    billLoading.value = false
  }
}

async function changeBillPage(offset: number) {
  const next = billPage.value + offset
  if (next < 1 || next > billPageCount.value) return
  billPage.value = next
  await loadBills()
}

function formatBillPeriod(start: string, end: string) {
  const formatter = new Intl.DateTimeFormat(undefined, {
    timeZone: 'Asia/Shanghai', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hourCycle: 'h23'
  })
  return `${formatter.format(new Date(start))} – ${formatter.format(new Date(new Date(end).getTime() - 60_000))}`
}

async function settleBill() {
  const bill = billToSettle.value
  if (!bill) return
  billToSettle.value = null
  if (busy.value) return
  busy.value = true
  try {
    await dedicatedLineAPI.settleBill(props.user.id, bill.id)
    app.showSuccess(t('dedicatedLine.bills.settled'))
    await loadBills()
  } catch (e) {
    app.showError((e as Error).message || t('dedicatedLine.failed'))
  } finally {
    busy.value = false
  }
}

async function perform(action: 'save' | 'disable' | 'test') {
  if (busy.value || selectedLine.value?.pending) return
  busy.value = true
  error.value = ''
  try {
    if (action === 'test') {
      preview.value = null
      preview.value = await dedicatedLineAPI.test(props.user.id, { ...draft })
      return
    }
    if (action === 'disable') await dedicatedLineAPI.disable(props.user.id, draft.line_id, draft.revision)
    else await dedicatedLineAPI.save(props.user.id, { ...draft })
    draft.key = ''
    app.showSuccess(t('common.saved'))
    emit('close')
  } catch (e) {
    error.value = (e as Error).message || t('dedicatedLine.failed')
  } finally {
    busy.value = false
  }
}
</script>
