<template>
  <div class="overflow-hidden rounded-xl border border-gray-200 dark:border-dark-700">
    <div class="max-h-[45vh] overflow-auto" tabindex="0" :aria-label="t('dedicatedLine.usage.history')">
      <table class="w-full whitespace-nowrap text-left text-sm tabular-nums">
        <thead class="sticky top-0 z-10 bg-gray-50 text-xs text-gray-500 dark:bg-dark-900 dark:text-gray-400">
          <tr>
            <th v-for="col in columns" :key="col" scope="col" class="px-3 py-3 font-medium">
              {{ t('dedicatedLine.usage.' + col) }}
            </th>
          </tr>
        </thead>
        <tbody class="divide-y divide-gray-100 dark:divide-dark-700">
          <tr v-for="row in rows" :key="row.request_id" class="hover:bg-gray-50 dark:hover:bg-dark-700/50">
            <td class="px-3 py-3">
              <div>{{ row.used_at.slice(0, 10) }}</div>
              <div class="text-xs text-gray-500 dark:text-gray-400">{{ row.used_at.slice(11) }}</div>
            </td>
            <td class="px-3 py-3">
              <div class="max-w-60 whitespace-normal break-all font-medium">{{ row.model }}</div>
              <div class="text-xs text-gray-500 dark:text-gray-400">{{ row.type }} · {{ t(row.stream ? 'dedicatedLine.usage.stream' : 'dedicatedLine.usage.standard') }}</div>
            </td>
            <td class="px-3 py-3">
              {{ number(row.input_tokens) }} <span class="text-gray-400">/</span> {{ number(row.output_tokens) }}
            </td>
            <td class="px-3 py-3">{{ number(row.cache_read) }} <span class="text-gray-400">/</span> {{ number(row.cache_write) }}</td>
            <td class="px-3 py-3">{{ row.duration || '—' }}</td>
            <td class="min-w-52 max-w-72 whitespace-normal break-words px-3 py-3 text-xs leading-5">{{ row.details || '—' }}</td>
            <td class="px-3 py-3">
              <button type="button" class="font-medium text-primary-600 hover:underline dark:text-primary-400"
                :aria-expanded="expanded === row.request_id" @click="expanded = expanded === row.request_id ? '' : row.request_id">
                {{ t(expanded === row.request_id ? 'dedicatedLine.usage.less' : 'dedicatedLine.usage.more') }}
              </button>
              <dl v-if="expanded === row.request_id" class="mt-2 max-w-64 whitespace-normal break-all text-xs leading-5">
                <dt class="text-gray-500 dark:text-gray-400">{{ t('dedicatedLine.usage.request') }}</dt><dd class="select-all font-mono">{{ row.request_id }}</dd>
                <dt class="text-gray-500 dark:text-gray-400">{{ t('dedicatedLine.usage.group') }}</dt><dd>{{ row.group || '—' }}</dd>
                <dt class="text-gray-500 dark:text-gray-400">IP</dt><dd>{{ row.ip || '—' }}</dd>
              </dl>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
    <Pagination v-if="total > pageSize" :total="total" :page="page" :page-size="pageSize" :show-page-size-selector="false"
      :show-jump="true" @update:page="emit('page', $event)" />
  </div>
</template>

<script setup lang="ts">
import { ref } from 'vue'
import { useI18n } from 'vue-i18n'
import type { LineUsageRecord } from '@/api/dedicatedLineUsage'
import Pagination from './Pagination.vue'

defineProps<{ rows: LineUsageRecord[]; total: number; page: number; pageSize: number }>()
const emit = defineEmits<{ page: [page: number] }>()
const { t } = useI18n()
const columns = ['time', 'model', 'tokens', 'cache', 'duration', 'details', 'request']
const expanded = ref('')
const number = (value: number) => value.toLocaleString()
</script>
