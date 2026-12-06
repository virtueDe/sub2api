<template>
  <section class="mt-4 border-t border-gray-200 pt-4 dark:border-dark-400">
    <h4 class="mb-1 text-sm font-medium text-gray-700 dark:text-gray-300">
      {{ t('admin.groups.domesticTools.title') }}
    </h4>
    <p class="mb-3 text-xs text-gray-500 dark:text-gray-400">
      {{ t('admin.groups.domesticTools.description') }}
    </p>
    <div class="space-y-3">
      <fieldset
        v-for="tool in DOMESTIC_TOOL_NAMES"
        :key="tool"
        class="rounded-lg border border-gray-200 px-3 pb-3 dark:border-dark-500"
      >
        <legend class="px-1 text-sm font-medium text-gray-700 dark:text-gray-300">
          {{ toolLabels[tool] }}
        </legend>
        <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <div class="min-w-0 space-y-2">
            <label class="block">
              <span class="input-label">{{ t('admin.groups.domesticTools.upstreamPath') }}</span>
              <select
                :value="modelValue[tool].pathMode"
                class="input"
                @change="updateTool(tool, { pathMode: ($event.target as HTMLSelectElement).value as DomesticToolFields['pathMode'] })"
              >
                <option value="default">
                  {{ t('admin.groups.domesticTools.defaultPath', { path: DOMESTIC_TOOL_PATHS[tool] }) }}
                </option>
                <option value="custom">{{ t('admin.groups.domesticTools.customPath') }}</option>
              </select>
            </label>
            <input
              v-if="modelValue[tool].pathMode === 'custom'"
              :value="modelValue[tool].path"
              :aria-label="t('admin.groups.domesticTools.customPath')"
              :placeholder="DOMESTIC_TOOL_PATHS[tool]"
              type="text"
              pattern="/.*"
              class="input"
              autocomplete="off"
              spellcheck="false"
              required
              @input="updateTool(tool, { path: ($event.target as HTMLInputElement).value })"
            />
          </div>
          <label class="block">
            <span class="input-label">{{ t('admin.groups.domesticTools.price', { unit: units[tool] }) }}</span>
            <input
              :value="modelValue[tool].price ?? ''"
              type="number"
              min="0"
              step="any"
              class="input"
              @input="updatePrice(tool, $event)"
            />
          </label>
        </div>
      </fieldset>
    </div>
  </section>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { DomesticToolName } from '@/types'
import { DOMESTIC_TOOL_NAMES, DOMESTIC_TOOL_PATHS, type DomesticToolFields, type DomesticToolForm } from './domesticTools'

const props = defineProps<{ modelValue: DomesticToolForm }>()
const emit = defineEmits<{ 'update:modelValue': [value: DomesticToolForm] }>()
const { t } = useI18n()

const toolLabels: Record<DomesticToolName, string> = {
  search: 'Search',
  fetch: 'Fetch',
  ocr: 'OCR',
  asr: 'ASR',
  tts: 'TTS'
}

const units = computed(() => ({
  search: t('admin.groups.domesticTools.thousandCalls'),
  fetch: t('admin.groups.domesticTools.thousandCalls'),
  ocr: t('admin.groups.domesticTools.thousandPages'),
  asr: t('admin.groups.domesticTools.hour'),
  tts: t('admin.groups.domesticTools.tenThousandCharacters')
}))

function updateTool(tool: DomesticToolName, fields: Partial<DomesticToolFields>) {
  emit('update:modelValue', {
    ...props.modelValue,
    [tool]: { ...props.modelValue[tool], ...fields }
  })
}

function updatePrice(tool: DomesticToolName, event: Event) {
  const price = (event.target as HTMLInputElement).valueAsNumber
  updateTool(tool, { price: Number.isFinite(price) ? price : null })
}
</script>
