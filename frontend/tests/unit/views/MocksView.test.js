import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createMemoryHistory, createRouter } from 'vue-router'
import MocksView from '@/views/MocksView.vue'
import { api } from '@/api/client.js'

vi.mock('@/api/client.js', () => ({
  api: { listMocks: vi.fn(), getMock: vi.fn(), updateMock: vi.fn(), deleteMock: vi.fn() },
}))

const info = { id: 'recording', key_id: 1, model: 'example', endpoint: '/v1/chat/completions', request_id: 'original',
  created_ms: 10000, expires_ms: null, duration_us: 1234000, size_bytes: 100, flush_count: 3 }
const detail = { ...info, response: { status: 200, content_type: 'text/event-stream', body: 'data: recorded output\n\n' } }
async function visit(path) {
  const router = createRouter({ history: createMemoryHistory(), routes: [
    { path: '/keys/:keyId/mocks/:mockId?', component: MocksView },
  ] })
  await router.push(path)
  await router.isReady()
  const wrapper = mount(MocksView, { global: { plugins: [router] } })
  await flushPromises()
  return { wrapper, router }
}
describe('per-key recordings', () => {
  beforeEach(() => {
    vi.resetAllMocks()
    api.listMocks.mockResolvedValue({ mocks: [info], has_more: true })
    api.getMock.mockResolvedValue(detail)
  })
  it('paginates metadata without fetching recorded bodies', async () => {
    const { wrapper } = await visit('/keys/1/mocks')
    expect(api.listMocks).toHaveBeenCalledWith('1', 25, 0)
    expect(api.getMock).not.toHaveBeenCalled()
    expect(wrapper.get('a').attributes('href')).toContain('/keys/1/mocks/recording')
    await wrapper.findAll('button').find(b => b.text() === 'Next').trigger('click')
    await flushPromises()
    expect(api.listMocks).toHaveBeenLastCalledWith('1', 25, 25)
    wrapper.unmount()
  })
  it('edits retention and requires confirmation before deleting a recording', async () => {
    const { wrapper, router } = await visit('/keys/1/mocks/recording')
    expect(wrapper.get('pre').text()).toContain('recorded output')
    await wrapper.get('select').setValue(false)
    await wrapper.get('input').setValue(90)
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(api.updateMock).toHaveBeenCalledWith('1', 'recording', 90)
    expect(wrapper.get('[role="status"]').text()).toContain('updated')
    const click = async text => wrapper.findAll('button').find(b => b.text() === text).trigger('click')
    await click('Delete recording')
    expect(api.deleteMock).not.toHaveBeenCalled()
    await click('Delete permanently')
    await flushPromises()
    expect(api.deleteMock).toHaveBeenCalledWith('1', 'recording')
    expect(router.currentRoute.value.path).toBe('/keys/1/mocks')
    wrapper.unmount()
  })
  it('explains a stale log link', async () => {
    api.getMock.mockRejectedValue(new Error('recording expired, deleted or unavailable'))
    const { wrapper } = await visit('/keys/1/mocks/stale')
    expect(wrapper.text()).toContain('recording expired, deleted or unavailable')
    expect(wrapper.find('form').exists()).toBe(false)
    wrapper.unmount()
  })
})
