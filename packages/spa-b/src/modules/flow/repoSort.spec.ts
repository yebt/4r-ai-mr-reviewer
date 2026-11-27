import { beforeEach, describe, expect, it } from 'vitest'
import { loadRepoSort, saveRepoSort, sortRepos } from './repoSort'

const repos = [
  { id: 'w', name: 'Webcloster Storage' },
  { id: 'h', name: 'hrms Back' },
  { id: 's', name: 'Sensei Frontend' },
  { id: 'a', name: 'stackd' },
]

describe('sortRepos', () => {
  it('sorts by name ignoring case, so lowercase names are not pushed to the end', () => {
    expect(sortRepos(repos, 'name', new Map()).map((r) => r.id)).toEqual(['h', 's', 'a', 'w'])
  })

  it('keeps the name order when attention counts change', () => {
    const attention = new Map([['w', 3]])
    expect(sortRepos(repos, 'name', attention).map((r) => r.id)).toEqual(['h', 's', 'a', 'w'])
  })

  it('puts repos that need attention first, then by name', () => {
    const attention = new Map([
      ['w', 1],
      ['a', 2],
    ])
    expect(sortRepos(repos, 'attention', attention).map((r) => r.id)).toEqual(['a', 'w', 'h', 's'])
  })

  it('does not mutate the input', () => {
    const copy = [...repos]
    sortRepos(repos, 'name', new Map())
    expect(repos).toEqual(copy)
  })
})

// This sandbox's Node/jsdom combo leaves `window.localStorage` undefined.
function installMemoryStorage() {
  const data = new Map<string, string>()
  const storage: Partial<Storage> = {
    getItem: (key) => data.get(key) ?? null,
    setItem: (key, value) => void data.set(key, value),
  }
  Object.defineProperty(window, 'localStorage', { value: storage, configurable: true })
}

describe('repo sort preference', () => {
  beforeEach(installMemoryStorage)

  it('defaults to name and remembers a valid choice', () => {
    expect(loadRepoSort()).toBe('name')
    saveRepoSort('attention')
    expect(loadRepoSort()).toBe('attention')
  })

  it('ignores an unknown stored value and survives storage that throws', () => {
    window.localStorage.setItem('4r:flow-repo-sort', 'stars')
    expect(loadRepoSort()).toBe('name')

    Object.defineProperty(window, 'localStorage', {
      get: () => {
        throw new Error('blocked')
      },
      configurable: true,
    })
    expect(loadRepoSort()).toBe('name')
    expect(() => saveRepoSort('attention')).not.toThrow()
  })
})
