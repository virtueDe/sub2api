import { defineComponent, h, ref } from 'vue'
import { mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import type { DomesticToolConfig } from '@/types'
import DomesticToolConfigFields from '../DomesticToolConfigFields.vue'
import { createDomesticToolForm, serializeDomesticToolForm } from '../domesticTools'

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string, values?: { path?: string; unit?: string }) => values?.path ?? values?.unit ?? key
  })
}))

function mountFields(config?: DomesticToolConfig) {
  const model = ref(createDomesticToolForm(config))
  const wrapper = mount(defineComponent({
    setup: () => () => h(DomesticToolConfigFields, {
      modelValue: model.value,
      'onUpdate:modelValue': value => { model.value = value }
    })
  }))
  return { wrapper, payload: () => serializeDomesticToolForm(model.value) }
}

describe('Domestic tool configuration', () => {
  it('supports custom upstream paths, paid tools, and explicitly free tools', async () => {
    const { wrapper, payload } = mountFields()
    expect(wrapper.findAll('option[value="default"]').map(option => option.text())).toEqual([
      '/v1/tools/searc', '/v1/tools/fetch', '/v1/tools/ocr', '/v1/tools/asr', '/v1/tools/tts'
    ])
    expect(payload()).toEqual({})

    const [search, fetch] = wrapper.findAll('fieldset')
    await search.get('select').setValue('custom')
    await search.get('input[type="text"]').setValue('/api/web/search')
    await search.get('input[type="number"]').setValue('1.25')
    await fetch.get('input[type="number"]').setValue('0')

    expect(payload()).toEqual({
      search: { path: '/api/web/search', price: 1.25 },
      fetch: { price: 0 }
    })
  })

  it('loads saved settings and clears them when the price and custom path are removed', async () => {
    const { wrapper, payload } = mountFields({ ocr: { path: '/api/ocr', price: 0 } })
    const ocr = wrapper.findAll('fieldset')[2]
    expect(ocr.get<HTMLInputElement>('input[type="text"]').element.value).toBe('/api/ocr')
    expect(ocr.get<HTMLInputElement>('input[type="number"]').element.value).toBe('0')

    await ocr.get('input[type="number"]').setValue('')
    await ocr.get('select').setValue('default')

    expect(ocr.find('input[type="text"]').exists()).toBe(false)
    expect(payload()).toEqual({})
  })
})
