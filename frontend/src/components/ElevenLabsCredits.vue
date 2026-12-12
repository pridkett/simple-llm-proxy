<template>
  <section v-if="accounts.length" class="card mt-4" aria-labelledby="elevenlabs-credits-title">
    <div class="px-6 py-4 border-b border-gray-100 dark:border-gray-700">
      <h2 id="elevenlabs-credits-title" class="text-base font-semibold text-gray-900 dark:text-gray-100">ElevenLabs Credits</h2>
      <p class="text-xs text-gray-500 dark:text-gray-400 mt-0.5">
        Each account's credit meter next to the credits this proxy recorded in the same period.
      </p>
    </div>
    <div class="divide-y divide-gray-100 dark:divide-gray-700">
      <article v-for="a in accounts" :key="a.account" class="px-6 py-4" data-test="credit-account">
        <div class="flex flex-wrap items-baseline justify-between gap-2">
          <div>
            <p class="text-sm font-medium text-gray-900 dark:text-gray-100">
              <span v-if="a.subscription" class="capitalize">{{ a.subscription.tier }}</span>
              <span v-else>ElevenLabs account</span>
              <code class="ml-2 text-xs text-gray-500 dark:text-gray-400">{{ a.account }}</code>
            </p>
            <p class="text-xs text-gray-500 dark:text-gray-400 mt-0.5">{{ a.models.join(', ') }}</p>
          </div>
          <p v-if="a.subscription" class="text-xs text-gray-500 dark:text-gray-400">
            Resets {{ formatDate(a.subscription.period_resets_at) }}
          </p>
        </div>

        <template v-if="a.subscription">
          <div
            class="mt-3 h-2.5 w-full overflow-hidden rounded-full bg-gray-100 dark:bg-gray-700 flex"
            role="meter"
            :aria-valuenow="a.subscription.credits_used"
            aria-valuemin="0"
            :aria-valuemax="a.subscription.credits_limit"
            :aria-label="`${a.subscription.credits_used} of ${a.subscription.credits_limit} credits used`"
          >
            <div class="h-full bg-indigo-500" :style="{ width: segments(a).proxy + '%' }" data-test="proxy-segment" />
            <div class="h-full" :class="usedTone(a)" :style="{ width: segments(a).other + '%' }" />
          </div>
          <p class="mt-2 text-sm text-gray-900 dark:text-gray-100">
            {{ formatNumber(a.subscription.credits_used) }} of {{ formatNumber(a.subscription.credits_limit) }} credits used
            <span class="text-gray-500 dark:text-gray-400">· {{ formatNumber(a.subscription.credits_remaining) }} left</span>
          </p>
        </template>
        <p v-if="a.error" class="mt-2 text-xs text-amber-700 dark:text-amber-400" data-test="credit-error">
          Account meter unavailable: {{ a.error }}
        </p>

        <p class="mt-1 text-sm text-gray-700 dark:text-gray-300" data-test="proxy-line">
          Via this proxy: {{ formatNumber(a.proxy.credits) }} credits
          <span v-if="a.proxy.share_of_used != null">({{ percent(a.proxy.share_of_used) }})</span>
          in {{ formatNumber(a.proxy.calls) }} {{ a.proxy.calls === 1 ? 'call' : 'calls' }}
          · est. {{ formatMoney(Number(a.proxy.estimated_usd)) }}
          <span class="text-gray-500 dark:text-gray-400">since {{ formatDate(a.proxy.since) }}</span>
        </p>
        <ul class="mt-1 space-y-0.5 text-xs text-gray-500 dark:text-gray-400">
          <li v-if="a.proxy.calls > a.proxy.credited_calls">
            {{ a.proxy.calls - a.proxy.credited_calls }} of these calls reported no credits.
          </li>
          <li v-if="!a.proxy.records_complete" class="text-amber-700 dark:text-amber-400">
            Log retention covers only part of this period, so the proxy's share is understated.
          </li>
          <li v-if="hasOverage(a)" class="text-amber-700 dark:text-amber-400">
            Overage this period: {{ a.subscription.current_overage.amount }} {{ a.subscription.current_overage.currency.toUpperCase() }}
          </li>
        </ul>
      </article>
    </div>
  </section>
</template>

<script setup>
import { ref, watch, onMounted } from 'vue'
import { api } from '../api/client.js'
import { formatMoney, formatNumber } from '../utils/usage.js'
import { formatDate } from '../utils/dates.js'

// refresh changes whenever the parent reloads, so the card reloads with it.
const props = defineProps({ refresh: { type: Number, default: 0 } })
const accounts = ref([])

async function load() {
  try {
    const report = await api.elevenLabsCredits()
    accounts.value = Array.isArray(report?.accounts) ? report.accounts : []
  } catch {
    // The card is optional: without ElevenLabs data the dashboard is unchanged.
    accounts.value = []
  }
}

onMounted(load)
watch(() => props.refresh, load)

function segments(a) {
  const { credits_used: used, credits_limit: limit } = a.subscription
  if (!limit) return { proxy: 0, other: 0 }
  const usedPct = Math.min(100, (used / limit) * 100)
  const proxyPct = Math.min(usedPct, (Math.min(a.proxy.credits, used) / limit) * 100)
  return { proxy: proxyPct, other: usedPct - proxyPct }
}

function usedTone(a) {
  const ratio = a.subscription.credits_used / (a.subscription.credits_limit || 1)
  if (ratio >= 0.95) return 'bg-red-400'
  if (ratio >= 0.8) return 'bg-amber-400'
  return 'bg-gray-300 dark:bg-gray-500'
}

function percent(share) {
  return `${(share * 100).toLocaleString(undefined, { maximumFractionDigits: 1 })}%`
}

function hasOverage(a) {
  const overage = a.subscription?.current_overage
  return overage && Number(overage.amount) > 0
}
</script>
