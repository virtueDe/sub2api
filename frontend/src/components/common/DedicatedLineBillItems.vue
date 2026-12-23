<template>
  <ul class="space-y-1.5 text-xs tabular-nums text-gray-600 dark:text-gray-300">
    <li v-for="(item, i) in items" :key="i" class="flex flex-wrap justify-between gap-x-3 gap-y-1">
      <span class="break-all font-medium">{{ item.model }}</span>
      <span class="break-all">{{ t('dedicatedLine.models.calls', { count: item.count }) }} × {{ lineMoney(item.sale_price) }} = <b>{{ lineMoney(item.amount) }}</b></span>
    </li>
  </ul>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { lineMoney, type LineModelItem } from '@/api/dedicatedLine'

defineProps<{ items: LineModelItem[] }>()
const { t } = useI18n()
</script>
