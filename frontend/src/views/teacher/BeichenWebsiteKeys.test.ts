import { mount } from '@vue/test-utils'
import { expect, it } from 'vitest'
import type { BeichenWebsiteKeyInventory } from '../../api/types'
import BeichenWebsiteKeys from './BeichenWebsiteKeys.vue'

const props = { needsRefresh: false, hint: '', busy: false, refreshing: false, readFailed: false, refreshError: '' }
const observed = '2026-11-21T02:30:00Z'
const key = {
  id: 1, name: '测试 Key', key_prefix: 'sk-fix', group_id: 31, group_name: null, rate: null,
  created_at: null, last_seen: observed, credential_id: null,
}

it('列出完整清单，保留分组、脱敏前缀和各 Key 的匹配状态', () => {
  const inventory: BeichenWebsiteKeyInventory = {
    status: 'current', last_seen: observed,
    keys: [
      { ...key, status: 'active', enabled: true, match_status: 'unmatched' },
      { ...key, id: 2, status: 'inactive', enabled: false, match_status: 'unmatched' },
      { ...key, id: 3, status: 'active', enabled: true, match_status: 'matched', credential_id: 'cc-school' },
      { ...key, id: 4, status: 'active', enabled: true, match_status: 'ambiguous' },
    ],
  }
  const wrapper = mount(BeichenWebsiteKeys, { props: { ...props, inventory, credentials: [
    { credential_id: 'cc-school', label: '学校渠道' },
  ] } })
  const rows = wrapper.findAll('tbody tr')
  expect(rows[0].text()).toContain('测试 Key sk-fix…')
  expect(rows[0].text()).toContain('#31')
  expect(rows.map(row => row.findAll('td').at(-1)?.text())).toEqual([
    '未匹配校内 Key（官网仍启用）', '未匹配校内 Key', '学校渠道', '匹配不唯一',
  ])
  wrapper.unmount()
})

it('收到会话过期的刷新结果后保留最近清单与失败页信息', async () => {
  const inventory: BeichenWebsiteKeyInventory = {
    status: 'current', last_seen: observed,
    keys: [{ ...key, group_id: 62, group_name: '[CC2]测试分组', rate: '0.6',
      status: 'active', enabled: true, credential_id: 'cc-school', match_status: 'matched' }],
  }
  const wrapper = mount(BeichenWebsiteKeys, { props: { ...props, inventory } })
  expect(wrapper.emitted('refresh')).toBeUndefined()
  await wrapper.get('button').trigger('click')
  expect(wrapper.emitted('refresh')).toHaveLength(1)
  await wrapper.setProps({
    inventory: { ...inventory, status: 'session_expired', last_error: '读取第 2 页失败，沿用上次清单',
      failed_page: 2, match_issues: { insufficient_key_evidence: 1 } },
    needsRefresh: true, hint: '北辰网页会话已过期。请重新授权。',
  })
  expect(wrapper.get('[role="status"]').text()).toContain('会话已过期')
  expect(wrapper.text()).toContain('最近成功读取')
  expect(wrapper.text()).toContain('失败页码 · 第 2 页')
  expect(wrapper.text()).toContain('读取第 2 页失败，沿用上次清单')
  expect(wrapper.get('[aria-label="官网 Key 匹配问题"]').text()).toContain('凭据证据不足 · 1 项')
  expect(wrapper.get('tbody').text()).toContain('[CC2]测试分组')
  expect(wrapper.get('tbody').text()).toContain('0.6x')
  wrapper.unmount()
})
