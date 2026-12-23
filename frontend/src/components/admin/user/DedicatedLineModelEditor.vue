<template>
  <div class="min-w-0 space-y-3 rounded-xl border border-gray-200 p-3 dark:border-dark-700">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <h4 class="font-medium">{{ t('dedicatedLine.models.count', { count: prices.length }) }}</h4>
      <div class="flex flex-wrap gap-2">
        <button type="button" class="btn btn-secondary btn-sm" :disabled="!canSync || loading" @click="emit('sync')">
          <Icon name="refresh" size="sm" class="mr-1.5" :class="{ 'animate-spin': loading }" />
          {{ t('dedicatedLine.models.sync') }}
        </button>
        <button type="button" class="btn btn-secondary btn-sm" :disabled="loading" @click="add">
          {{ t('dedicatedLine.models.add') }}
        </button>
      </div>
    </div>
    <p v-if="error" role="alert" class="text-xs text-red-600 dark:text-red-400">{{ error }}</p>
    <p class="text-xs leading-5 text-gray-500 dark:text-gray-400">{{ t('dedicatedLine.models.hint') }}</p>
    <template v-if="prices.length">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <input v-if="prices.length > 6" v-model.trim="search" class="input max-w-xs" type="search" :placeholder="t('dedicatedLine.models.search')" />
        <button v-if="Number(cost) > 0 && Number(sale) > 0" type="button" class="text-xs font-medium text-primary-600 dark:text-primary-400" @click="fill">
          {{ t('dedicatedLine.models.fill') }}
        </button>
      </div>
      <div class="max-h-72 overflow-y-auto">
        <div class="sticky top-0 z-10 hidden grid-cols-[minmax(0,1.4fr)_1fr_1fr_2rem] gap-2 bg-gray-50 px-1 py-2 text-xs text-gray-500 dark:bg-dark-800 dark:text-gray-400 sm:grid">
          <span>{{ t('dedicatedLine.models.model') }}</span>
          <span>{{ t('dedicatedLine.cost') }}</span>
          <span>{{ t('dedicatedLine.sale') }}</span>
        </div>
        <div v-for="{ price, index } in visible" :key="index" class="grid grid-cols-[1fr_1fr_2rem] items-center gap-2 border-b border-gray-100 px-1 py-2 last:border-b-0 dark:border-dark-700 sm:grid-cols-[minmax(0,1.4fr)_1fr_1fr_2rem]">
          <input v-model.trim="price.model" class="input col-span-3 min-w-0 sm:col-span-1" :aria-label="t('dedicatedLine.models.model')" :placeholder="t('dedicatedLine.models.model')" maxlength="255" />
          <input v-model.trim="price.cost_price" class="input min-w-0" inputmode="decimal" :aria-label="t('dedicatedLine.cost') + ' ' + price.model" :placeholder="t('dedicatedLine.cost')" />
          <input v-model.trim="price.sale_price" class="input min-w-0" inputmode="decimal" :aria-label="t('dedicatedLine.sale') + ' ' + price.model" :placeholder="t('dedicatedLine.sale')" />
          <button type="button" class="rounded-md p-1.5 text-gray-400 hover:text-red-600" :aria-label="t('dedicatedLine.models.remove') + ' ' + price.model" @click="prices.splice(index, 1)">
            <Icon name="x" size="sm" />
          </button>
        </div>
      </div>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import type { LineModelPrice } from '@/api/dedicatedLine'

const props = defineProps<{ cost: string; sale: string; canSync: boolean; loading: boolean; error: string }>()
const prices = defineModel<LineModelPrice[]>({ required: true })
const emit = defineEmits<{ sync: [] }>()
const { t } = useI18n()
const search = ref('')
const visible = computed(() => prices.value.map((price, index) => ({ price, index }))
  .filter(({ price }) => price.model.toLowerCase().includes(search.value.toLowerCase())))

function add() {
  search.value = ''
  prices.value.unshift({ model: '' })
}

function fill() {
  for (const price of prices.value) {
    if (!price.cost_price && !price.sale_price) {
      price.cost_price = props.cost
      price.sale_price = props.sale
    }
  }
}
</script>
