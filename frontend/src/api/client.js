/**
 * API client for the LLM Proxy admin endpoints.
 *
 * Auth model: session cookie (HttpOnly, browser-managed).
 * The frontend NEVER reads the session token — it uses credentials:'include' on
 * every fetch so the browser attaches the cookie automatically.
 * No Authorization header. No localStorage reads for auth.
 */

import { useSession } from '../composables/useSession.js'
import router from '../router/index.js'

const BASE_URL = import.meta.env.VITE_API_URL || ''

async function request(path, options = {}) {
  const res = await fetch(`${BASE_URL}${path}`, {
    ...options,
    credentials: 'include', // browser attaches HttpOnly session cookie automatically
    headers: {
      'Content-Type': 'application/json',
      ...(options.headers || {}),
      // NO Authorization header — session is cookie-based
    },
  })

  if (res.status === 401) {
    // 401 loop prevention: only redirect if we're not already on the login page
    if (router.currentRoute.value.path !== '/login') {
      const { clearSession } = useSession()
      clearSession()
      window.location.href = '/#/login'
    }
    return null // return null (not throw) so callers can detect unauthenticated state
  }

  if (!res.ok) {
    let message = `HTTP ${res.status}`
    try {
      const body = await res.json()
      message = body?.error?.message || message
    } catch {
      // ignore parse errors
    }
    const err = new Error(message)
    err.status = res.status
    throw err
  }

  // 204 No Content — return null (no body to parse)
  if (res.status === 204) return null

  return res.json()
}

function mcpConnectionPath(server) {
  return `/api/mcp/connections/${encodeURIComponent(server)}`
}

export const api = {
  elevenLabsCredits() {
    return request('/admin/elevenlabs/credits')
  },
  listMocks(keyId, limit, offset) {
    return request(`/admin/api-keys/${keyId}/mocks?limit=${limit}&offset=${offset}`)
  },
  getMock(keyId, id) {
    return request(`/admin/api-keys/${keyId}/mocks/${encodeURIComponent(id)}`)
  },
  updateMock(keyId, id, minutes) {
    return request(`/admin/api-keys/${keyId}/mocks/${encodeURIComponent(id)}`, {
      method: 'PATCH', body: JSON.stringify({ retention_minutes: minutes })
    })
  },
  deleteMock(keyId, id) {
    return request(`/admin/api-keys/${keyId}/mocks/${encodeURIComponent(id)}`, { method: 'DELETE' })
  },
  mcpConnections() {
    return request('/api/mcp/connections/')
  },
  startMcpOAuth(server) {
    return request(`/api/mcp/oauth/${encodeURIComponent(server)}`, { method: 'POST' })
  },
  disconnectMcpOAuth(server) {
    return request(`/api/mcp/oauth/${encodeURIComponent(server)}`, { method: 'DELETE' })
  },
  saveMcpKey(server, key) {
    return request(mcpConnectionPath(server), { method: 'PUT', body: JSON.stringify({ key }) })
  },
  mintMcpToken(server) {
    return request(`${mcpConnectionPath(server)}/token`, { method: 'POST' })
  },
  revokeMcpToken(server) {
    return request(`${mcpConnectionPath(server)}/token`, { method: 'DELETE' })
  },
  disconnectMcp(server) {
    return request(mcpConnectionPath(server), { method: 'DELETE' })
  },

  /** GET /health – no auth required */
  health() {
    return fetch(`${BASE_URL}/health`).then((r) => r.json())
  },

  /** GET /admin/me – returns current authenticated user */
  me() {
    return request('/admin/me')
  },

  /** POST /auth/logout – destroys session */
  logout() {
    return request('/auth/logout', { method: 'POST' })
  },

  /** GET /admin/status */
  status() {
    return request('/admin/status')
  },

  /** GET /admin/config */
  config() {
    return request('/admin/config')
  },

  /** POST /admin/reload – re-reads config file and updates the router */
  reload() {
    return request('/admin/reload', { method: 'POST' })
  },

  /**
   * GET /admin/logs
   * @param {{ limit?: number, offset?: number, model?: string, team_id?: number, app_id?: number,
   *           provider?: string, pool_name?: string, key_id?: number,
   *           date_from?: string, date_to?: string, session_id?: string, client_user_id?: string, request_type?: string }} params
   */
  logs(params = {}) {
    const qs = new URLSearchParams()
    if (params.limit) qs.set('limit', String(params.limit))
    if (params.offset != null && params.offset !== '') qs.set('offset', String(params.offset))
    if (params.model) qs.set('model', params.model)
    if (params.mock) qs.set('mock', params.mock)
    if (params.request_type) qs.set('request_type', params.request_type)
    if (params.session_id) qs.set('session_id', params.session_id)
    if (params.client_user_id) qs.set('client_user_id', params.client_user_id)
    if (params.team_id > 0) qs.set('team_id', String(params.team_id))
    if (params.app_id > 0) qs.set('app_id', String(params.app_id))
    if (params.provider) qs.set('provider', params.provider)
    if (params.pool_name) qs.set('pool_name', params.pool_name)
    if (params.key_id > 0) qs.set('key_id', String(params.key_id))
    if (params.date_from) qs.set('date_from', params.date_from)
    if (params.date_to) qs.set('date_to', params.date_to)
    if (params.date_before) qs.set('date_before', params.date_before)
    if (params.unattributed) qs.set('unattributed', params.unattributed)
    const query = qs.toString() ? `?${qs}` : ''
    return request(`/admin/logs${query}`)
  },

  /** GET /admin/logs/meta — returns distinct values for all filter dimensions */
  logsMeta() {
    return request('/admin/logs/meta')
  },

  /**
   * GET /admin/logs/{requestId} — returns full log detail with body snippets and telemetry
   * @param {string} requestId
   */
  logDetail(requestId) {
    return request(`/admin/logs/${encodeURIComponent(requestId)}`)
  },

  /** GET /admin/models */
  models() {
    return request('/admin/models')
  },

  /**
   * POST /v1/chat/completions (non-streaming)
   * @param {string} model
   * @param {Array<{role:string,content:string}>} messages
   * @param {{ temperature?: number }} options
   */
  chatCompletion(model, messages, options = {}) {
    const body = { model, messages, stream: false }
    if (options.temperature !== undefined) body.temperature = options.temperature
    return request('/admin/chat/completions', { method: 'POST', body: JSON.stringify(body) })
  },

  /**
   * POST /v1/chat/completions (streaming)
   * Returns the raw Response body so the caller can read it as a stream.
   * @param {string} model
   * @param {Array<{role:string,content:string}>} messages
   * @param {{ temperature?: number, signal?: AbortSignal, chargeKeyId?: number }} options
   */
  async chatCompletionStream(model, messages, options = {}) {
    const body = { model, messages, stream: true }
    if (options.temperature !== undefined) body.temperature = options.temperature

    const headers = { 'Content-Type': 'application/json' }
    if (options.chargeKeyId) headers['X-Charge-Key-ID'] = String(options.chargeKeyId)

    const res = await fetch(`${BASE_URL}/admin/chat/completions`, {
      method: 'POST',
      credentials: 'include', // HttpOnly session cookie
      headers,
      body: JSON.stringify(body),
      signal: options.signal,
    })

    if (!res.ok) {
      let message = `HTTP ${res.status}`
      try {
        const b = await res.json()
        message = b?.error?.message || message
      } catch { /* ignore */ }
      const err = new Error(message)
      err.status = res.status
      throw err
    }

    return res.body  // ReadableStream
  },

  /** GET /admin/costmap — returns cost map status */
  costMapStatus() {
    return request('/admin/costmap')
  },

  /** POST /admin/costmap/reload — triggers a fresh download of the cost map */
  costMapReload() {
    return request('/admin/costmap/reload', { method: 'POST' })
  },

  /**
   * PUT /admin/costmap/url — updates the source URL for future reloads
   * @param {string} url
   */
  costMapSetURL(url) {
    return request('/admin/costmap/url', {
      method: 'PUT',
      body: JSON.stringify({ url }),
    })
  },

  /**
   * GET /admin/costmap/models — returns all cost map model entries sorted by name.
   * Each entry has name, input_cost_per_token, output_cost_per_token, max_tokens, etc.
   */
  costMapModels() {
    return request('/admin/costmap/models')
  },

  /**
   * GET /admin/models/{model} — returns model detail with cost information
   * @param {string} modelName
   */
  modelDetail(modelName) {
    return request(`/admin/models/${encodeURIComponent(modelName)}`)
  },

  /**
   * PATCH /admin/models/{model}/cost_map_key — set a cost map key override
   * @param {string} modelName
   * @param {string} costMapKey  e.g. "openai/gpt-4"
   */
  patchModelCostMapKey(modelName, costMapKey) {
    return request(`/admin/models/${encodeURIComponent(modelName)}/cost_map_key`, {
      method: 'PATCH',
      body: JSON.stringify({ cost_map_key: costMapKey }),
    })
  },

  /**
   * PATCH /admin/models/{model}/costs — set a fully custom cost spec
   * @param {string} modelName
   * @param {object} costs  Fields matching costmap.ModelSpec
   */
  patchModelCosts(modelName, costs) {
    return request(`/admin/models/${encodeURIComponent(modelName)}/costs`, {
      method: 'PATCH',
      body: JSON.stringify(costs),
    })
  },

  /**
   * DELETE /admin/models/{model}/costs — clear any cost override, reverting to auto-detection
   * @param {string} modelName
   */
  deleteModelCosts(modelName) {
    return request(`/admin/models/${encodeURIComponent(modelName)}/costs`, {
      method: 'DELETE',
    })
  },

  /** GET /admin/keys/mine — returns API keys the current user can access */
  myKeys() {
    return request('/admin/keys/mine')
  },

  /** GET /admin/users — returns all authenticated users (admin only) */
  users() {
    return request('/admin/users')
  },

  /** GET /admin/teams — returns all teams */
  teams() {
    return request('/admin/teams')
  },

  /** POST /admin/teams — create a team { name } */
  createTeam(data) {
    return request('/admin/teams', { method: 'POST', body: JSON.stringify(data) })
  },

  /** DELETE /admin/teams/:id */
  deleteTeam(id) {
    return request(`/admin/teams/${id}`, { method: 'DELETE' })
  },

  /** GET /admin/teams/mine — teams the current user belongs to */
  myTeams() {
    return request('/admin/teams/mine')
  },

  /** GET /admin/teams/:id/members */
  teamMembers(teamId) {
    return request(`/admin/teams/${teamId}/members`)
  },

  /** PUT /admin/teams/:id/members — add member { user_id, role } */
  addTeamMember(teamId, data) {
    return request(`/admin/teams/${teamId}/members`, { method: 'PUT', body: JSON.stringify(data) })
  },

  /** DELETE /admin/teams/:id/members/:userId */
  removeTeamMember(teamId, userId) {
    return request(`/admin/teams/${teamId}/members/${userId}`, { method: 'DELETE' })
  },

  /** PATCH /admin/teams/:id/members/:userId — update role { role } */
  updateTeamMemberRole(teamId, userId, data) {
    return request(`/admin/teams/${teamId}/members/${userId}`, { method: 'PATCH', body: JSON.stringify(data) })
  },

  /** GET /admin/applications?team_id=N */
  applications(teamId) {
    const qs = teamId ? `?team_id=${teamId}` : ''
    return request(`/admin/applications${qs}`)
  },

  /** POST /admin/applications — create { team_id, name } */
  createApplication(data) {
    return request('/admin/applications', { method: 'POST', body: JSON.stringify(data) })
  },

  /** DELETE /admin/applications/:id */
  deleteApplication(id) {
    return request(`/admin/applications/${id}`, { method: 'DELETE' })
  },

  /** GET /admin/applications/{id}/keys — list keys for an application */
  apiKeys(appId) {
    return request(`/admin/applications/${appId}/keys`)
  },

  /** POST /admin/applications/{id}/keys — create a new key */
  createAPIKey(appId, body) {
    return request(`/admin/applications/${appId}/keys`, {
      method: 'POST',
      body: JSON.stringify(body),
    })
  },

  /** DELETE /admin/api-keys/{id} — revoke a key */
  revokeAPIKey(keyId) {
    return request(`/admin/api-keys/${keyId}`, { method: 'DELETE' })
  },

  /** PATCH /admin/api-keys/{id} — update mutable key fields (name, limits, budget, allowed models) */
  updateAPIKey(keyId, body) {
    return request(`/admin/api-keys/${keyId}`, {
      method: 'PATCH',
      body: JSON.stringify(body),
    })
  },

  /**
   * GET /admin/spend — returns aggregated spend data with pre-computed alerts.
   * @param {{ from?: string, to?: string, teamId?: number, appId?: number, keyId?: number }} params
   *   from/to: YYYY-MM-DD strings (user-facing inclusive dates).
   *   teamId/appId/keyId: positive integer IDs for filtering.
   *   Only positive integers (> 0) are sent as query params. Zero, NaN, and negative
   *   values are treated as "no filter" and omitted from the query string.
   */
  spend(params = {}) {
    const qs = new URLSearchParams()
    if (params.from) qs.set('from', params.from)
    if (params.to) qs.set('to', params.to)
    if (params.teamId && params.teamId > 0) qs.set('team_id', String(params.teamId))
    if (params.appId && params.appId > 0) qs.set('app_id', String(params.appId))
    if (params.keyId && params.keyId > 0) qs.set('key_id', String(params.keyId))
    const query = qs.toString() ? `?${qs}` : ''
    return request(`/admin/spend${query}`)
  },

  /** GET /admin/usage — reporting over finalized logged calls; until is exclusive. */
  usage(params = {}) {
    const qs = new URLSearchParams()
    for (const field of ['from', 'to', 'since', 'until', 'timezone', 'interval', 'group_by', 'model', 'unattributed']) {
      if (params[field]) qs.set(field, params[field])
    }
    for (const field of ['team_id', 'app_id', 'key_id']) {
      if (Number.isInteger(params[field]) && params[field] > 0) qs.set(field, String(params[field]))
    }
    return request(`/admin/usage?${qs}`)
  },

  /** GET /admin/webhooks — returns merged YAML + UI webhooks */
  webhooks() {
    return request('/admin/webhooks')
  },

  /**
   * POST /admin/webhooks — create a UI webhook
   * @param {{ url: string, events: string[], secret: string, enabled: boolean }} data
   */
  createWebhook(data) {
    return request('/admin/webhooks', { method: 'POST', body: JSON.stringify(data) })
  },

  /**
   * PUT /admin/webhooks/{id} — update a UI webhook
   * @param {number} id
   * @param {{ url: string, events: string[], secret: string, enabled: boolean }} data
   */
  updateWebhook(id, data) {
    return request(`/admin/webhooks/${id}`, { method: 'PUT', body: JSON.stringify(data) })
  },

  /**
   * DELETE /admin/webhooks/{id} — delete a UI webhook
   * @param {number} id
   */
  deleteWebhook(id) {
    return request(`/admin/webhooks/${id}`, { method: 'DELETE' })
  },

  /**
   * GET /admin/events — returns paginated notification events
   * @param {{ limit?: number, offset?: number, event_type?: string }} params
   */
  events(params = {}) {
    const qs = new URLSearchParams()
    if (params.limit) qs.set('limit', String(params.limit))
    if (params.offset) qs.set('offset', String(params.offset))
    if (params.event_type) qs.set('event_type', params.event_type)
    const query = qs.toString() ? `?${qs}` : ''
    return request(`/admin/events${query}`)
  },
}
