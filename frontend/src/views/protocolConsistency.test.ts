import { flushPromises, mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import type { BeichenModelCapability, BeichenStudentOffers } from '../api/types'
import type { TeacherOverview } from '../utils/beichenModels'
import BeichenSchoolModels from './teacher/BeichenSchoolModels.vue'
import StudentModels from './student/StudentModels.vue'

const teacherAPI = vi.hoisted(() => ({
  beichenOverview: vi.fn(), modelUsage: vi.fn(),
  syncBeichen: vi.fn(), requestBeichenProbes: vi.fn(), beichenProbes: vi.fn(),
  previewBeichenRebind: vi.fn(), applyBeichenRebind: vi.fn(), rescanBeichenCatalog: vi.fn(),
  enableBeichenModelsBatch: vi.fn(), enableBeichenModel: vi.fn(), updateModel: vi.fn(), setBeichenModelPrice: vi.fn(),
}))
const studentAPI = vi.hoisted(() => ({
  organizations: vi.fn(), modelCatalog: vi.fn(),
}))
vi.mock('../api/teacher', () => ({ teacherAPI }))
vi.mock('../api/student', () => ({ studentAPI }))

const modelID = 'claude-consistency'
const checkedAt = '2026-11-21T12:00:00Z'
const studentOffers: BeichenStudentOffers = {
  model_id: modelID, scope: 'school_reference', status: 'stable', recommended_protocol: 'openai_compatible',
  quotes: [{
    protocol: 'openai_compatible', route_ref: 'chat-route', quote_version: 'quote-chat',
    quoted_at: checkedAt, effective_at: checkedAt, valid_until: null, price_status: 'quoted',
    unit: 'credits_per_million_tokens', source: 'follow', bands: [{
      min_input_tokens: 0, max_input_tokens: null,
      rates: { input: '110', output: '220', cache_read: '0', cache_write: '0',
        cache_write_5m: '0', cache_write_1h: null, cache_write_12h: null },
    }],
  }],
}
const capability: BeichenModelCapability = {
  model: modelID, credential_id: 'key-1', credential_label: '渠道一',
  supported_protocols: ['anthropic', 'openai_compatible'], available_protocols: ['openai_compatible'],
  recommended_protocol: 'openai_compatible',
  protocol_details: [
    { protocol: 'anthropic', binding_ready: true, probe_state: 'failed' },
    { protocol: 'openai_compatible', binding_ready: true, probe_state: 'passed' },
  ],
  catalog_state: 'key_listed', availability: 'available', price_state: 'confirmed', price_blocker: null,
  multiplier_state: 'current', probe_state: 'passed', binding_state: 'ready', action_hint: '可使用推荐协议接入。',
}
const overview: TeacherOverview = {
  datasets: [], comparison: [],
  models: [{
    model: modelID, credential_id: 'key-1', mode: 'follow', price_status: 'confirmed',
    price_conditions_exact: { billing_mode: 'token', input_price: '0.00001', output_price: '0.00002', cache_read_price: '0', cache_write_price: '0' },
    upstream_rates: { input: 1000000, output: 2000000, cache_read: 0, cache_write: 0 },
    school_rates: { input: 100000000, output: 200000000, cache_read: 0, cache_write: 0 },
  }],
  model_catalog: [{
    model: modelID, school_status: 'active', published: true, can_enable: false, activation: 'active',
    student_offers: studentOffers,
    student_offer_routes: [{
      binding_id: 'chat-binding', credential_id: 'key-1', credential_revision: checkedAt, evidence_since: checkedAt,
      group_id: 7, priority: 1, protocol: 'openai_compatible', route_ref: 'chat-route',
      dispatch_eligible: true, probe_state: 'passed', probe_checked_at: checkedAt, stable: true, reason_codes: [],
      quote: studentOffers.quotes[0],
    }],
    preferred_routes: [{ school_model: modelID, provider_id: 'north', credential_id: 'key-1', credential_label: '渠道一', adapter: 'openai_compatible', priority: 1, state: 'ready', effective_multiplier_text: '0.1' }],
    protocols: ['anthropic', 'openai_compatible'], probe_state: 'passed',
    route_availability: {
      protocols: capability.supported_protocols, available_protocols: capability.available_protocols,
      recommended_protocol: capability.recommended_protocol, availability: capability.availability,
    },
  }],
}

describe('教师诊断与学生的协议报价', () => {
  it('学生使用后端选定的报价协议，教师保有原有线路诊断', async () => {
    teacherAPI.beichenOverview.mockResolvedValue(overview)
    teacherAPI.modelUsage.mockResolvedValue({
      range: 'month', start: null, end: '2026-11-21T12:00:00+08:00', timezone: 'Asia/Shanghai',
      totals: { credits: '0', tokens: 0, input_tokens: 0, output_tokens: 0, cache_read_tokens: 0, cache_write_tokens: 0, calls: 0, pending_calls: 0 },
      models: [], students: [], keys: [],
    })
    const studentRow = { school_model_id: 'school-model', model_id: modelID, allowed_projects: [], raw_entry: { student_offers: studentOffers } }
    studentAPI.modelCatalog.mockResolvedValue({ directory: { models: [studentRow] }, items: [studentRow], total: 1 })
    studentAPI.organizations.mockResolvedValue([])

    const teacher = mount(BeichenSchoolModels, {
      props: { providerId: 'north' },
      global: { stubs: { AppDialog: true, RouterLink: true } },
    })
    const student = mount(StudentModels, {
      global: { stubs: {
        LoadingRegion: { template: '<div><slot/></div>' }, AppDialog: true, StatusBadge: true, EmptyState: true,
        RouterLink: { template: '<a><slot/></a>' },
      } },
    })
    await flushPromises()

    const teacherRow = teacher.get(`[data-model="${modelID}"]`)
    expect(teacherRow.get('[data-testid="student-reference"]').text()).toContain('OpenAI Chat')
    expect(teacherRow.get('[data-testid="model-group"]').text()).toBe('可使用')

    const studentCard = student.get(`[data-model="${modelID}"]`)
    expect(studentCard.get('.quote-caption').text()).toContain('OpenAI Chat')
    expect(studentCard.get('.featured-rates').text()).toContain('110')
    expect(studentCard.text()).not.toMatch(/探活|可用性|倍率/)
    teacher.unmount()
    student.unmount()
  })
})
