import { beforeEach, describe, expect, it, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { PiniaColada } from '@pinia/colada'
import { defineComponent, h } from 'vue'
import TelegramSection from './TelegramSection.vue'
import * as telegramApi from '../api'
import type { TelegramTarget } from '../types'

vi.mock('../api')

vi.mock('@shared/composables/useToast', () => ({
  useToast: () => ({ success: vi.fn(), error: vi.fn(), info: vi.fn() }),
}))

const mockedListTelegramTargets = vi.mocked(telegramApi.listTelegramTargets)
const mockedDuplicateTelegramTarget = vi.mocked(telegramApi.duplicateTelegramTarget)

function makeTarget(overrides: Partial<TelegramTarget> = {}): TelegramTarget {
  return {
    id: 't1',
    name: 'Internal channel',
    chatId: '-1004396084945',
    threadId: '3',
    isDefault: false,
    isBot: false,
    createdAt: '2026-01-01T00:00:00.000Z',
    ...overrides,
  }
}

/** Renders the slot inline — sidesteps Reka's portals/pointer-driven menus in jsdom. */
const PassThrough = defineComponent({
  inheritAttrs: false,
  setup(_props, { slots }) {
    return () => slots.default?.()
  },
})

/** Stand-in for Reka's `DropdownMenuItem`: a plain button that emits `select`. */
const MenuItemStub = defineComponent({
  props: { disabled: { type: Boolean, default: false } },
  emits: ['select'],
  setup(props, { slots, emit }) {
    return () =>
      h(
        'button',
        {
          type: 'button',
          role: 'menuitem',
          disabled: props.disabled,
          onClick: () => emit('select', new Event('select')),
        },
        slots.default?.(),
      )
  },
})

async function mountSection() {
  const wrapper = mount(TelegramSection, {
    attachTo: document.body,
    global: {
      plugins: [createPinia(), PiniaColada],
      stubs: {
        DropdownMenuRoot: PassThrough,
        DropdownMenuTrigger: PassThrough,
        DropdownMenuPortal: PassThrough,
        DropdownMenuContent: PassThrough,
        DropdownMenuSeparator: true,
        DropdownMenuItem: MenuItemStub,
        DialogPortal: PassThrough,
        DialogOverlay: true,
        ConfirmDialog: true,
        Fab: true,
      },
    },
  })
  await flushPromises()
  return wrapper
}

function findMenuItem(wrapper: Awaited<ReturnType<typeof mountSection>>, label: string) {
  const item = wrapper.findAll('[role="menuitem"]').find((el) => el.text() === label)
  if (!item) throw new Error(`menu item "${label}" not found`)
  return item
}

describe('TelegramSection — Duplicate', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('duplicates the target and opens the edit form for the copy, noting the bot token is kept', async () => {
    // Contract: the copy is never default and never inherits isBot.
    const source = makeTarget({ id: 't1', name: 'Internal channel', isDefault: true, isBot: true })
    const copy = makeTarget({ id: 't2', name: 'Internal channel (copy)', isDefault: false, isBot: false })
    mockedListTelegramTargets.mockResolvedValueOnce([source])
    mockedListTelegramTargets.mockResolvedValue([source, copy])
    mockedDuplicateTelegramTarget.mockResolvedValueOnce(copy)

    const wrapper = await mountSection()

    await findMenuItem(wrapper, 'Duplicate').trigger('click')
    await flushPromises()

    expect(mockedDuplicateTelegramTarget).toHaveBeenCalledWith('t1')

    const dialog = document.body.querySelector('[role="dialog"]')
    expect(dialog).not.toBeNull()
    expect(dialog!.textContent).toContain('Edit duplicated target')
    expect(dialog!.textContent).toContain('bot token')
    expect(dialog!.textContent).toContain('not copied')
    // The edit form is prefilled from the COPY (not the source).
    const nameInput = dialog!.querySelector<HTMLInputElement>('input[autocomplete="off"]')
    expect(nameInput?.value).toBe('Internal channel (copy)')
    expect(dialog!.textContent).toContain('Save changes')

    wrapper.unmount()
  })

  it('keeps the edit dialog closed when duplicating fails', async () => {
    mockedListTelegramTargets.mockResolvedValue([makeTarget({ id: 't1' })])
    mockedDuplicateTelegramTarget.mockRejectedValueOnce(new Error('Telegram target not found'))

    const wrapper = await mountSection()

    await findMenuItem(wrapper, 'Duplicate').trigger('click')
    await flushPromises()

    expect(mockedDuplicateTelegramTarget).toHaveBeenCalledWith('t1')
    expect(document.body.querySelector('[role="dialog"]')).toBeNull()

    wrapper.unmount()
  })
})
