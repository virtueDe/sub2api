<template>
  <div class="mt-2 border-t border-gray-200/70 pt-2 dark:border-dark-700" data-testid="reference-video-prices">
    <div class="mb-1 text-xs font-medium text-gray-600 dark:text-dark-300" :title="t('modelPlaza.table.referenceVideoHint')">
      {{ t('modelPlaza.table.referenceVideo') }}
    </div>
    <div class="flex flex-wrap items-center gap-1.5">
      <span
        v-for="[label, price] in prices"
        :key="label"
        class="inline-flex items-center gap-1 rounded-md bg-gray-100 px-2 py-0.5 font-mono text-xs text-gray-800 dark:bg-dark-700/60 dark:text-gray-200"
      >
        <span class="font-sans text-gray-500 dark:text-dark-400">{{ label }}</span>
        {{ price }}
        <span class="font-sans text-gray-500 dark:text-dark-400">{{ t('modelPlaza.table.perUnitSecond') }}</span>
      </span>
    </div>
  </div>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'

defineProps<{ prices: [string, string][] }>()
const { t } = useI18n()
</script>
