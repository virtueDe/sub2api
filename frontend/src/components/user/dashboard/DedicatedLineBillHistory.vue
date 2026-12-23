<template>
  <BaseDialog show :title="t('dedicatedLine.runpayTitle')" @close="emit('close')">
    <div class="space-y-4 text-sm text-gray-700 dark:text-gray-200">
      <div class="flex items-center justify-between gap-3">
        <p class="min-w-0 break-all font-medium">
          {{ source.name }}<template v-if="source.key_tail"> · <span class="whitespace-nowrap">Key ••••{{ source.key_tail }}</span></template>
        </p>
        <button type="button" class="btn btn-secondary btn-sm shrink-0" :disabled="busy" @click="load(status, page)">
          <Icon name="refresh" size="sm" class="mr-1.5" :class="{ 'animate-spin': busy }" />
          {{ t('common.refresh') }}
        </button>
      </div>
      <div class="flex flex-wrap items-center justify-between gap-2">
        <div class="inline-flex rounded-xl bg-gray-100 p-1 dark:bg-dark-800" role="group" :aria-label="t('dedicatedLine.bills.status')">
          <button v-for="filter in filters" :key="filter" type="button" :aria-pressed="status === filter"
            class="rounded-lg px-4 py-1.5 font-medium transition-colors focus-visible:ring-2 focus-visible:ring-primary-500"
            :class="status === filter ? 'bg-white text-primary-700 shadow-sm dark:bg-dark-600 dark:text-primary-300' : 'text-gray-500 hover:text-gray-900 dark:text-gray-400 dark:hover:text-white'"
            @click="filter !== status && load(filter, 1)">
            {{ t(`dedicatedLine.bills.${filter}`) }}
          </button>
        </div>
        <span v-if="bills" class="text-xs tabular-nums text-gray-500 dark:text-gray-400">{{ t('dedicatedLine.bills.total', { count: bills.total }) }}</span>
      </div>
      <p v-if="busy" role="status" class="py-10 text-center text-gray-500">{{ t('common.loading') }}</p>
      <p v-else-if="failed" role="alert" class="py-8 text-center text-red-600 dark:text-red-400">{{ t('dedicatedLine.bills.loadFailed') }}</p>
      <template v-else-if="bills?.items.length">
        <table class="w-full table-fixed text-left tabular-nums">
          <thead class="text-xs text-gray-500 dark:text-gray-400">
            <tr>
              <th scope="col" class="w-[55%] pb-2 font-medium">{{ t('dedicatedLine.bills.period') }}</th>
              <th scope="col" class="pb-2 text-right font-medium">{{ t('dedicatedLine.bills.amount') }}</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="bill in bills.items" :key="bill.id" class="border-t border-gray-100 dark:border-dark-700">
              <td class="py-3 pr-2 text-xs leading-6 sm:text-sm">
                <time :datetime="bill.period_start" class="block">{{ formatTime(bill.period_start) }}</time>
                <span class="text-gray-500 dark:text-gray-400">– {{ formatTime(bill.period_end, true) }}</span>
              </td>
              <td class="py-3 text-right">
                <p class="break-all font-semibold text-gray-900 dark:text-white">{{ lineMoney(bill.amount) }}</p>
                <div class="mt-1 flex flex-wrap justify-end gap-1">
                  <span v-if="bill.review_required" class="badge badge-warning">{{ t('dedicatedLine.bills.review') }}</span>
                  <span class="badge" :class="bill.status === 'paid' ? 'badge-success' : 'badge-warning'">{{ t(`dedicatedLine.bills.${bill.status}`) }}</span>
                </div>
              </td>
            </tr>
          </tbody>
        </table>
        <div v-if="pages > 1" class="flex items-center justify-end gap-3">
          <button type="button" class="btn btn-secondary btn-xs" :disabled="page <= 1" @click="load(status, page - 1)">{{ t('dedicatedLine.bills.previous') }}</button>
          <span class="text-xs tabular-nums text-gray-500">{{ page }} / {{ pages }}</span>
          <button type="button" class="btn btn-secondary btn-xs" :disabled="page >= pages" @click="load(status, page + 1)">{{ t('dedicatedLine.bills.next') }}</button>
        </div>
      </template>
      <p v-else class="py-10 text-center text-gray-500 dark:text-gray-400">
        {{ t(status === 'unpaid' ? 'dedicatedLine.bills.noUnpaid' : 'dedicatedLine.bills.noPaid') }}
      </p>
    </div>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { dedicatedLineAPI, lineMoney, type MyRunpayBill, type MyRunpayBillPage, type MyRunpayBillSource } from '@/api/dedicatedLine'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Icon from '@/components/icons/Icon.vue'

const props = defineProps<{ source: MyRunpayBillSource }>()
const emit = defineEmits<{ close: []; unpaid: [count: number] }>()
const { t } = useI18n()
const filters = ['unpaid', 'paid'] as const
const status = ref<MyRunpayBill['status']>('unpaid')
const page = ref(1)
const bills = ref<MyRunpayBillPage>()
const pages = computed(() => bills.value ? Math.ceil(bills.value.total / bills.value.page_size) : 0)
const busy = ref(false)
const failed = ref(false)
let requestId = 0

const formatter = new Intl.DateTimeFormat('zh-CN', {
  timeZone: 'Asia/Shanghai', year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hourCycle: 'h23'
})
function formatTime(timestamp: string, exclusiveEnd = false) {
  // Show the last included minute even for partial periods that end between minutes.
  return formatter.format(new Date(timestamp).getTime() - (exclusiveEnd ? 1 : 0))
}

async function load(filter: MyRunpayBill['status'], nextPage: number): Promise<void> {
  const id = ++requestId
  status.value = filter
  page.value = nextPage
  bills.value = undefined
  failed.value = false
  busy.value = true
  try {
    const result = await dedicatedLineAPI.myBills(props.source, filter, nextPage)
    if (id !== requestId) return
    // Settlement may have removed the last item from this page.
    if (nextPage > 1 && !result.items.length) return load(filter, 1)
    bills.value = result
    if (filter === 'unpaid') emit('unpaid', result.total)
  } catch {
    if (id === requestId) failed.value = true
  } finally {
    if (id === requestId) busy.value = false
  }
}

onMounted(() => load('unpaid', 1))
</script>
