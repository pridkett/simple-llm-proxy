import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import ElevenLabsCredits from '@/components/ElevenLabsCredits.vue'

const report = {
  accounts: [
    {
      account: 'el_3f9a0c1b2d4e',
      models: ['narrator', 'sfx'],
      subscription: {
        tier: 'creator', status: 'active',
        credits_used: 40000, credits_limit: 100000, credits_remaining: 60000,
        period_start: '2026-11-20T00:00:00Z', period_resets_at: '2026-12-20T00:00:00Z',
        refresh_period: 'monthly_period', current_overage: { amount: '0', currency: 'usd' },
      },
      proxy: {
        since: '2026-11-20T00:00:00Z', calls: 812, credited_calls: 800, credits: 30000,
        priced_calls: 812, estimated_usd: '6.6', share_of_used: 0.75, records_complete: false,
      },
    },
    {
      account: 'el_000000000002',
      models: ['restricted'],
      error: 'ElevenLabs credential may not read its subscription; grant the key user read access',
      proxy: {
        since: '2026-11-11T00:00:00Z', calls: 1, credited_calls: 1, credits: 6,
        priced_calls: 1, estimated_usd: '0.0012', records_complete: true,
      },
    },
  ],
}

function respond(body, ok = true) {
  global.fetch = vi.fn().mockResolvedValue({
    ok, status: ok ? 200 : 500, json: () => Promise.resolve(body),
  })
}

describe('ElevenLabsCredits', () => {
  beforeEach(() => localStorage.clear())
  afterEach(() => vi.restoreAllMocks())

  it('reconciles each account meter with the proxy', async () => {
    respond(report)
    const wrapper = mount(ElevenLabsCredits)
    await flushPromises()
    expect(global.fetch).toHaveBeenCalledWith('/admin/elevenlabs/credits', expect.anything())
    const [shared, restricted] = wrapper.findAll('[data-test="credit-account"]')

    expect(shared.text()).toContain('creator')
    expect(shared.text()).toContain('el_3f9a0c1b2d4e')
    expect(shared.text()).toContain('narrator, sfx')
    expect(shared.text()).toContain('40,000 of 100,000 credits used')
    expect(shared.text()).toContain('60,000 left')
    const proxy = shared.find('[data-test="proxy-line"]').text()
    expect(proxy).toContain('30,000 credits')
    expect(proxy).toContain('(75%)')
    expect(proxy).toContain('812 calls')
    expect(proxy).toContain('$6.6000')
    expect(shared.text()).toContain('12 of these calls reported no credits.')
    expect(shared.text()).toContain('Log retention covers only part of this period')
    expect(shared.text()).not.toContain('Overage')
    expect(shared.find('[data-test="proxy-segment"]').attributes('style')).toContain('width: 30%')
    expect(shared.find('[role="meter"]').attributes('aria-valuenow')).toBe('40000')

    expect(restricted.find('[role="meter"]').exists()).toBe(false)
    expect(restricted.find('[data-test="credit-error"]').text()).toContain('user read access')
    expect(restricted.find('[data-test="proxy-line"]').text()).toContain('1 call ')
    expect(restricted.find('[data-test="proxy-line"]').text()).not.toContain('%')
  })

  it('stays hidden without ElevenLabs accounts', async () => {
    respond({ accounts: [] })
    const wrapper = mount(ElevenLabsCredits)
    await flushPromises()
    expect(wrapper.find('section').exists()).toBe(false)
  })

  it('stays hidden when the report fails', async () => {
    respond({ error: { message: 'boom' } }, false)
    const wrapper = mount(ElevenLabsCredits)
    await flushPromises()
    expect(wrapper.find('section').exists()).toBe(false)
  })
})
