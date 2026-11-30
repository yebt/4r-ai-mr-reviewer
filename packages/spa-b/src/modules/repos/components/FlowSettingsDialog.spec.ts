import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import FlowSettingsDialog from './FlowSettingsDialog.vue'
import type { Repo } from '../types'

const { setFlowSettingsMock } = vi.hoisted(() => ({
  setFlowSettingsMock: vi.fn(),
}))

vi.mock('../store', () => ({
  useReposStore: () => ({ setFlowSettings: setFlowSettingsMock }),
}))

function makeRepo(overrides: Partial<Repo> = {}): Repo {
  return {
    id: 'r1',
    name: 'my-repo',
    url: 'https://gitlab.com/group/my-repo',
    accountId: 'acc1',
    providerId: '',
    model: '',
    defaultProfileId: '',
    webhookEnabled: false,
    webhookRequireConfirmation: false,
    webhookSecret: '',
    webhookPath: '',
    allowMainRelease: false,
    createdAt: '2026-01-01T00:00:00.000Z',
    ...overrides,
  }
}

async function mountDialog(repo: Repo | null = makeRepo()) {
  const wrapper = mount(FlowSettingsDialog, {
    props: { open: true, repo },
    global: {
      // Reka's DialogPortal teleports to document.body; stub Teleport so the
      // content renders inline inside the wrapper.
      stubs: { teleport: true },
      renderStubDefaultSlot: true,
    },
  })
  await flushPromises() // Reka's Presence mounts the content asynchronously
  return wrapper
}

function mainReleaseSwitch(wrapper: Awaited<ReturnType<typeof mountDialog>>) {
  return wrapper.get('[role="switch"][aria-label="Allow releases into main"]')
}

describe('FlowSettingsDialog', () => {
  beforeEach(() => {
    setFlowSettingsMock.mockReset()
  })

  it('renders the label, the helper text, and the switch reflecting the repo flag', async () => {
    const wrapper = await mountDialog(makeRepo({ allowMainRelease: true }))

    expect(wrapper.text()).toContain('Allow releases into main')
    expect(wrapper.text()).toContain(
      'Show Release on merge requests that target main. The merge is tagged as a main release (no -dev suffix).',
    )
    expect(mainReleaseSwitch(wrapper).attributes('aria-checked')).toBe('true')
  })

  it('saves immediately on toggle via store.setFlowSettings', async () => {
    setFlowSettingsMock.mockResolvedValueOnce(makeRepo({ allowMainRelease: true }))
    const wrapper = await mountDialog(makeRepo({ allowMainRelease: false }))

    await mainReleaseSwitch(wrapper).trigger('click')
    await flushPromises()

    expect(setFlowSettingsMock).toHaveBeenCalledWith('r1', { allowMainRelease: true })
  })

  it('shows an inline error when saving fails', async () => {
    setFlowSettingsMock.mockRejectedValueOnce(new Error('Save failed'))
    const wrapper = await mountDialog()

    await mainReleaseSwitch(wrapper).trigger('click')
    await flushPromises()

    expect(wrapper.text()).toContain('Save failed')
  })
})
