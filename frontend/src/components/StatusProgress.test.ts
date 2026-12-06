import { mount } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'
import StatusProgress from './StatusProgress.vue'

describe('StatusProgress', () => {
  it('places project mentor rejection at the project mentor review step', () => {
    const wrapper = mount(StatusProgress, { props: { current: 'rejected', completed: ['submitted'] } })
    const step = wrapper.findAll('li')[1]
    expect(step.text()).toContain('项目导师审核')
    expect(step.classes()).toContain('terminal')
  })

  it('labels teacher rejection as teacher review with failure state', () => {
    const wrapper = mount(StatusProgress, { props: { current: 'rejected_teacher', completed: ['submitted', 'mentor_review'] } })
    const step = wrapper.findAll('li')[1]
    expect(step.text()).toContain('导师审核')
    expect(step.text()).not.toContain('项目导师审核')
    expect(step.text()).not.toContain('已完成')
    expect(step.classes()).toContain('current')
    expect(step.classes()).toContain('terminal')
    expect(step.find('.progress-dot').exists()).toBe(true)
  })
})
