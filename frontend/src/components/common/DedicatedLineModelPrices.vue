<template>
  <div v-if="prices?.length" class="mt-3 min-w-0 text-xs">
    <p class="mb-1.5 font-medium text-gray-500 dark:text-gray-400">
      {{ t('dedicatedLine.models.count', { count: prices.length }) }}
      <span v-if="admin" class="ml-1">{{ t('dedicatedLine.models.priceOrder') }}</span>
    </p>
    <div class="flex max-h-32 flex-wrap gap-1.5 overflow-y-auto">
      <span v-for="price in prices" :key="price.model" class="inline-flex max-w-full flex-wrap items-baseline gap-x-2 rounded-md bg-gray-50 px-2.5 py-1.5 dark:bg-dark-700">
        <span class="break-all font-medium text-gray-800 dark:text-gray-100">{{ price.model }}</span>
        <span class="break-all tabular-nums text-gray-500 dark:text-gray-400">
          <template v-if="admin && price.cost_price">{{ lineMoney(price.cost_price) }} / </template>
          {{ price.sale_price ? lineMoney(price.sale_price) : t('dedicatedLine.models.unpriced') }}
        </span>
      </span>
    </div>
  </div>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { lineMoney, type LineModelPrice } from '@/api/dedicatedLine'

defineProps<{ prices?: LineModelPrice[]; admin?: boolean }>()
const { t } = useI18n()
</script>
