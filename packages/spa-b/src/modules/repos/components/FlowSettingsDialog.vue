<script setup lang="ts">
/**
 * Flow settings dialog for a single repo, opened from `RepositoriesSection`
 * — mirrors `WebhookDialog`'s shape (owns its `DialogRoot`, controlled via
 * the `open`/`repo` props and `update:open`).
 *
 * The "Allow releases into main" `Switch` saves immediately on toggle (no
 * separate "Save" step) via `store.setFlowSettings`, matching the backend's
 * `PATCH /repos/{id}/flow` shape (`{ allowMainRelease }`). When on, the Flow
 * MRs tab also offers "Release" on merge requests targeting `main`.
 */
import { ref, watch } from 'vue'
import { DialogContent, DialogDescription, DialogOverlay, DialogPortal, DialogRoot, DialogTitle } from 'reka-ui'
import { Alert, Switch, Text } from '@shared/ui/design-system'
import { useReposStore } from '../store'
import type { Repo } from '../types'
import { resolveErrorMessage } from '@shared/api/resolveErrorMessage'
import { restoreFocusOnClose } from '@shared/composables/focusAfterRemoval'

const props = defineProps<{
  open: boolean
  repo: Repo | null
  /** Where focus goes on close (the menu item that opened this unmounts). */
  restoreFocus?: () => HTMLElement | null | undefined
}>()

const emit = defineEmits<{
  'update:open': [value: boolean]
}>()

const store = useReposStore()

const saving = ref(false)
const actionError = ref<string | null>(null)

// Clear a stale error whenever the dialog closes or targets another repo.
// Each value is its own watch source so a refetch handing down a new repo
// object with the same id doesn't wipe in-progress state.
watch([() => props.open, () => props.repo?.id], () => {
  actionError.value = null
})

async function handleToggleAllowMainRelease(allowMainRelease: boolean) {
  if (!props.repo) return
  saving.value = true
  actionError.value = null
  try {
    await store.setFlowSettings(props.repo.id, { allowMainRelease })
  } catch (err) {
    actionError.value = resolveErrorMessage(err, 'Failed to update flow settings')
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <DialogRoot :open="open" @update:open="(value) => emit('update:open', value)">
    <DialogPortal>
      <DialogOverlay class="overlay z-20" />
      <DialogContent
        @close-auto-focus="(event: Event) => restoreFocusOnClose(event, props.restoreFocus)"
        class="fixed left-1/2 top-1/2 z-30 max-h-[85svh] w-[min(32rem,calc(100vw-2rem))] -translate-x-1/2 -translate-y-1/2 overflow-y-auto rounded-xl border border-line bg-bg-panel-raised p-5 shadow-token-lg focus:outline-none"
      >
        <DialogTitle class="text-md font-semibold">Flow settings</DialogTitle>
        <DialogDescription class="mt-1 text-sm text-text-muted">
          {{ repo ? `Configure the Flow workspace for "${repo.name}".` : 'Configure the repository Flow workspace.' }}
        </DialogDescription>

        <div v-if="repo" class="mt-4 flex flex-col gap-4">
          <div class="flex items-center justify-between gap-3">
            <div class="flex flex-col gap-0.5">
              <span class="text-sm font-medium text-text">Allow releases into main</span>
              <Text size="sm" muted>
                Show Release on merge requests that target main. The merge is tagged as a main release (no -dev
                suffix).
              </Text>
            </div>
            <Switch
              :model-value="repo.allowMainRelease"
              :disabled="saving"
              aria-label="Allow releases into main"
              @update:model-value="(value) => handleToggleAllowMainRelease(value === true)"
            />
          </div>

          <Alert v-if="actionError" status="danger">{{ actionError }}</Alert>
        </div>
      </DialogContent>
    </DialogPortal>
  </DialogRoot>
</template>
