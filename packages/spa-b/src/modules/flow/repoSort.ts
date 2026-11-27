/**
 * Order of the Flow repo picker. `name` is the stable default: the list only
 * moves when repos are added or renamed. `attention` floats repos with pending
 * work to the top, so it reshuffles as runs and reviews refresh — opt-in only.
 */
export type RepoSort = 'name' | 'attention'

export const REPO_SORT_OPTIONS: { label: string; value: RepoSort }[] = [
  { label: 'Name (A–Z)', value: 'name' },
  { label: 'Needs attention', value: 'attention' },
]

const STORAGE_KEY = '4r:flow-repo-sort'

// Case-insensitive, so "hrms" sorts beside "Hrms" instead of after every
// capitalized name (the server's ORDER BY name is case-sensitive).
const byName = new Intl.Collator(undefined, { sensitivity: 'base', numeric: true })

export function sortRepos<T extends { id: string; name: string }>(
  repos: readonly T[],
  sort: RepoSort,
  attention: ReadonlyMap<string, number>,
): T[] {
  return [...repos].sort((a, b) => {
    if (sort === 'attention') {
      const diff = (attention.get(b.id) ?? 0) - (attention.get(a.id) ?? 0)
      if (diff !== 0) return diff
    }
    return byName.compare(a.name, b.name)
  })
}

function isRepoSort(value: unknown): value is RepoSort {
  return REPO_SORT_OPTIONS.some((option) => option.value === value)
}

export function loadRepoSort(): RepoSort {
  try {
    const stored = window.localStorage.getItem(STORAGE_KEY)
    return isRepoSort(stored) ? stored : 'name'
  } catch {
    return 'name'
  }
}

export function saveRepoSort(sort: RepoSort): void {
  try {
    window.localStorage.setItem(STORAGE_KEY, sort)
  } catch {
    // Remembering the order is a convenience; never break the picker over it.
  }
}
