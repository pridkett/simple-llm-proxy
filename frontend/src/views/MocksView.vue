<template>
  <section class="max-w-6xl mx-auto px-4 py-6 sm:px-6 space-y-5">
    <header>
      <RouterLink v-if="mockId" class="text-sm text-indigo-600 dark:text-indigo-300" :to="listPath">All recordings for key {{ keyId }}</RouterLink>
      <h1 class="text-2xl font-semibold">{{ mockId ? 'Mock recording' : 'Mock recordings' }}</h1>
      <p v-if="!mockId" class="text-sm text-gray-500 dark:text-gray-400">Application key {{ keyId }}</p>
    </header>

    <LoadingSpinner v-if="loading" />
    <ErrorAlert v-if="error" title="Recording management" :message="error" />
    <div v-if="!loading && !mockId && page" class="space-y-4">
      <p v-if="!page.mocks.length" class="text-sm text-gray-500">No recordings on this page.</p>
      <div v-else class="overflow-x-auto">
        <table class="w-full text-sm text-left">
          <thead><tr class="border-b dark:border-gray-700">
            <th class="p-2">Model</th><th class="p-2">Endpoint</th><th class="p-2">Recorded</th>
            <th class="p-2">Duration</th><th class="p-2">Expires</th>
          </tr></thead>
          <tbody><tr v-for="item in page.mocks" :key="item.id" class="border-b dark:border-gray-700">
            <td class="p-2"><RouterLink class="text-indigo-600 dark:text-indigo-300 underline" :to="listPath + '/' + item.id">{{ item.model }}</RouterLink></td>
            <td class="p-2 font-mono">{{ item.endpoint }}</td><td class="p-2">{{ date(item.created_ms) }}</td>
            <td class="p-2">{{ duration(item) }}</td><td class="p-2">{{ date(item.expires_ms) }}</td>
          </tr></tbody>
        </table>
      </div>
      <nav v-if="offset || page.has_more" aria-label="Recording pages" class="flex gap-3">
        <button class="btn-secondary" :disabled="offset === 0" @click="paginate(-1)">Previous</button>
        <button class="btn-secondary" :disabled="!page.has_more" @click="paginate(1)">Next</button>
      </nav>
    </div>

    <article v-if="record && !loading" class="space-y-5">
      <dl class="grid grid-cols-[max-content_1fr] gap-x-5 gap-y-1 text-sm">
        <dt>Model</dt><dd>{{ record.model }}</dd>
        <dt>Endpoint</dt><dd class="font-mono break-all">{{ record.endpoint }}</dd>
        <dt>Recorded</dt><dd>{{ date(record.created_ms) }}</dd>
        <dt>Expires</dt><dd>{{ date(record.expires_ms) }}</dd>
        <dt>Source request</dt><dd class="font-mono break-all">{{ record.request_id }}</dd>
        <dt>Duration</dt><dd>{{ duration(record) }}</dd>
        <dt>Response</dt><dd>{{ record.response.status }} · {{ record.response.content_type }} · {{ record.size_bytes.toLocaleString() }} bytes · {{ record.flush_count }} flushes</dd>
      </dl>
      <details><summary class="cursor-pointer">Recorded response body</summary>
        <pre class="text-xs whitespace-pre-wrap break-all max-h-96 overflow-auto p-3 rounded bg-gray-100 dark:bg-gray-800">{{ record.response.body }}</pre>
      </details>

      <form class="flex flex-wrap items-end gap-3" @submit.prevent="save">
        <label class="text-sm">Retain from now
          <select v-model="forever" class="input block mt-1">
            <option :value="false">For a number of minutes</option><option :value="true">Indefinitely</option>
          </select>
        </label>
        <label v-if="!forever" class="text-sm">Minutes
          <input v-model.number="minutes" type="number" required min="1" max="153722867" step="1" class="input block mt-1">
        </label>
        <button type="submit" class="btn-primary" :disabled="busy">Save retention</button>
      </form>
      <p v-if="saved" role="status" class="text-sm">Retention updated.</p>

      <button v-if="!confirmDelete" class="btn-secondary" :disabled="busy" @click="confirmDelete = true">Delete recording</button>
      <div v-else class="flex flex-wrap gap-3 items-center text-sm">
        <span>Delete this recording permanently?</span>
        <button class="btn-secondary text-red-700" :disabled="busy" @click="remove">Delete permanently</button>
        <button class="btn-secondary" :disabled="busy" @click="confirmDelete = false">Cancel</button>
      </div>
    </article>
  </section>
</template>

<script setup>
import { computed, ref, watch } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import { api } from '../api/client.js'
import ErrorAlert from '../components/ErrorAlert.vue'
import LoadingSpinner from '../components/LoadingSpinner.vue'

const route = useRoute()
const router = useRouter()
const keyId = computed(() => route.params.keyId)
const mockId = computed(() => route.params.mockId)
const listPath = computed(() => `/keys/${keyId.value}/mocks`)
const pageSize = 25
const offset = computed(() => {
  const n = Number(route.query.offset)
  return Number.isSafeInteger(n) && n > 0 ? n : 0
})
const page = ref(null)
const record = ref(null)
const loading = ref(true)
const busy = ref(false)
const error = ref('')
const saved = ref(false)
const forever = ref(false)
const minutes = ref(20160)
const confirmDelete = ref(false)

const date = ms => ms == null ? 'Never' : new Date(ms).toLocaleString()
const duration = item => `${(item.duration_us / 1000).toLocaleString(undefined, { maximumFractionDigits: 1 })} ms`
function paginate(direction) {
  const next = Math.max(0, offset.value + direction * pageSize)
  router.push({ path: listPath.value, query: next ? { offset: next } : {} })
}

watch([keyId, mockId, offset], async ([key, id, skip], _, onCleanup) => {
  let active = true
  onCleanup(() => { active = false })
  page.value = record.value = null
  error.value = ''
  loading.value = true
  busy.value = saved.value = confirmDelete.value = false
  try {
    if (id) {
      const result = await api.getMock(key, id)
      if (active && result) {
        record.value = result
        forever.value = result.expires_ms == null
        minutes.value = forever.value ? 20160 : Math.max(1, Math.ceil((result.expires_ms - Date.now()) / 60000))
      }
    } else {
      const result = await api.listMocks(key, pageSize, skip)
      if (active) page.value = result
    }
  } catch (e) {
    if (active) error.value = e.message
  } finally {
    if (active) loading.value = false
  }
}, { immediate: true })

async function change(deleting) {
  if (busy.value) return
  const key = keyId.value
  const id = mockId.value
  const current = () => key === keyId.value && id === mockId.value
  busy.value = true
  saved.value = false
  error.value = ''
  try {
    if (deleting) {
      await api.deleteMock(key, id)
      if (current()) await router.push(listPath.value)
    } else {
      await api.updateMock(key, id, forever.value ? -1 : minutes.value)
      const result = await api.getMock(key, id)
      if (current()) {
        record.value = result
        saved.value = true
      }
    }
  } catch (e) {
    if (current()) {
      error.value = e.message
      if (e.status === 404) record.value = null
    }
  } finally {
    if (current()) busy.value = false
  }
}
const save = () => change(false)
const remove = () => change(true)
</script>
