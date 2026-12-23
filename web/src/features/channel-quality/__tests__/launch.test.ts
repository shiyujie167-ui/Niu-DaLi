/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { describe, expect, test } from 'vitest'

import { plannedChecks } from '../lib/catalog'
import {
  buildTarget,
  claudeModels,
  type LaunchForm,
  parseModels,
  preferredModel,
} from '../lib/launch'
import { DEFAULT_OPTIONS, matchPreset, PRESETS } from '../lib/presets'

const form: LaunchForm = {
  kind: 'channel',
  channelId: '7',
  baseUrl: '',
  key: '',
  name: '',
  models: ' claude-opus-5-5，claude-haiku-5-5, claude-opus-5-5 ',
  proxy: '',
  officialKey: ' sk-ant-official ',
  officialBaseUrl: '',
  options: DEFAULT_OPTIONS,
}
const channel = { id: 7, name: 'Main', models: 'gpt-5,claude-opus-5-5' }
const custom = {
  kind: 'custom' as const,
  baseUrl: ' https://user:pass@relay.example.com/v1 ',
  key: ' sk-test ',
}

test('only Claude models of a channel can be tested', () => {
  expect(claudeModels('gpt-5, claude-opus-5-5 ,Claude-Haiku-5-5,')).toEqual([
    'claude-opus-5-5',
    'Claude-Haiku-5-5',
  ])
})

test('model names may be separated the Chinese way, and count once', () => {
  expect(parseModels('a，b、c\nd; a')).toEqual(['a', 'b', 'c', 'd'])
  expect(parseModels(' , ')).toEqual([])
})

test.each([
  {
    models: ['claude-haiku-5-5', 'claude-opus-4-8', 'claude-opus-5-5'],
    expected: 'claude-opus-5-5',
  },
  {
    models: ['claude-haiku-5-5', 'claude-sonnet-5-5'],
    expected: 'claude-sonnet-5-5',
  },
  { models: ['anthropic.claude-v2'], expected: 'anthropic.claude-v2' },
  { models: [], expected: '' },
])('suggests "$expected" first', ({ models, expected }) => {
  expect(preferredModel(models)).toBe(expected)
})

describe('test target', () => {
  test('a saved channel is named by its id and never carries a channel key', () => {
    expect(buildTarget(form, channel)).toEqual({
      kind: 'channel',
      channelId: 7,
      name: '#7 Main',
      models: ['claude-opus-5-5', 'claude-haiku-5-5'],
      options: DEFAULT_OPTIONS,
      officialKey: 'sk-ant-official',
      officialBaseUrl: '',
    })
  })

  test('a saved channel without a named model is tested with its best one', () => {
    expect(buildTarget({ ...form, models: '' }, channel)?.models).toEqual([
      'claude-opus-5-5',
    ])
  })

  test('a custom endpoint is named by its host, unless the user names it', () => {
    const target = buildTarget({ ...form, ...custom }, undefined)
    expect(target).toMatchObject({
      kind: 'custom',
      key: 'sk-test',
      name: 'relay.example.com',
    })
    const named = buildTarget({ ...form, ...custom, name: ' A ' }, undefined)
    expect(named?.name).toBe('A')
  })

  test('a custom endpoint without a named model is asked for its own', () => {
    const target = buildTarget({ ...form, ...custom, models: '' }, undefined)
    expect(target?.models).toEqual([])
  })

  test.each([
    { name: 'no channel is chosen', change: {} },
    { name: 'the URL is incomplete', change: { ...custom, baseUrl: 'relay' } },
    { name: 'the key is missing', change: { ...custom, key: ' ' } },
  ])('cannot start while $name', ({ change }) => {
    expect(buildTarget({ ...form, ...change }, undefined)).toBeNull()
  })

  test('cannot start while the channel serves no Claude model', () => {
    const other = { ...channel, models: 'gpt-5' }
    expect(buildTarget({ ...form, models: '' }, other)).toBeNull()
  })
})

describe('settings', () => {
  const planned = (change: Partial<typeof DEFAULT_OPTIONS>, officialKey = '') =>
    plannedChecks({
      options: { ...DEFAULT_OPTIONS, ...change },
      models: ['claude-opus-5-5'],
      officialKey,
    })

  test.each(PRESETS)('$id is recognized until a switch changes', (preset) => {
    const options = { ...DEFAULT_OPTIONS, ...preset.switches }
    expect(matchPreset(options)).toBe(preset.id)
    expect(matchPreset({ ...options, cache: !options.cache })).toBeNull()
    expect(matchPreset({ ...options, effort: 'max' })).toBe(preset.id)
  })

  test('signatures are tested by default, and replayed officially with a key', () => {
    expect(planned({})).toEqual(
      expect.arrayContaining([
        'sig_fresh',
        'sig_verify',
        'sig_binding',
        'sig_fields',
        'sig_time',
      ])
    )
    expect(planned({})).not.toContain('sig_official')
    expect(planned({}, 'sk-ant')).toContain('sig_official')
  })

  test.each([
    { name: 'fingerprint', check: 'sig_fresh' },
    { name: 'audit', check: 'tokenizer' },
    { name: 'strict', check: 'betas' },
    { name: 'security', check: 'drift' },
    { name: 'compaction', check: 'compaction' },
    { name: 'cache', check: 'cache_1h' },
    { name: 'media', check: 'pdf' },
    { name: 'iq', check: 'pelican' },
    { name: 'all_models', check: 'models' },
  ] as const)('$name switches $check on and off', ({ name, check }) => {
    expect(planned({ [name]: true })).toContain(check)
    expect(planned({ [name]: false })).not.toContain(check)
  })
})
