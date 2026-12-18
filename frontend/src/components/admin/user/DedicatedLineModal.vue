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
        </fieldset>
        <p class="text-xs leading-5 text-gray-500 dark:text-gray-400">{{ t('dedicatedLine.terms') }}</p>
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
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Icon from '@/components/icons/Icon.vue'
import DedicatedLineUsageImport from './DedicatedLineUsageImport.vue'
import { dedicatedLineAPI, lineMoney, type LineConfig, type LineDraft, type LinePreview } from '@/api/dedicatedLine'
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
const draft = reactive<LineDraft>({ line_id: 0, name: t('dedicatedLine.defaultName'), endpoint: '', key: '', cost_price: '', sale_price: '', revision: 0 })
const preview = ref<LinePreview | null>(null)
const error = ref('')
const loaded = ref(false)
const busy = ref(false)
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
    ? { line_id: line.id, name: line.name, endpoint: line.endpoint, key: '', cost_price: line.cost_price, sale_price: line.sale_price, revision: line.revision }
    : { line_id: 0, name: t('dedicatedLine.defaultName'), endpoint: '', key: '', cost_price: '', sale_price: '', revision: 0 })
}

function openImport(line: LineConfig) {
  selectedLine.value = line
  importing.value = true
}

onMounted(async () => {
  try {
    lines.value = await dedicatedLineAPI.config(props.user.id)
    loaded.value = true
  } catch {
    app.showError(t('dedicatedLine.loadFailed'))
    close()
  }
})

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
