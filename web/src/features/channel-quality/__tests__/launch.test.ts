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

import {
  buildTarget,
  claudeModels,
  preferredModel,
  type LaunchForm,
} from '../lib/launch'

const form: LaunchForm = {
  kind: 'channel',
  channelId: '7',
  baseUrl: '',
  key: '',
  model: ' claude-opus-5-5 ',
  full: true,
}

test('only Claude models of a channel can be tested', () => {
  expect(claudeModels('gpt-5, claude-opus-5-5 ,Claude-Haiku-5-5,')).toEqual([
    'claude-opus-5-5',
    'Claude-Haiku-5-5',
  ])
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
  test('a saved channel is named by its id and never carries a key', () => {
    expect(buildTarget(form, { id: 7, name: 'Main' })).toEqual({
      kind: 'channel',
      channelId: 7,
      name: '#7 Main',
      model: 'claude-opus-5-5',
      full: true,
    })
  })

  test('a custom endpoint is named by its host only', () => {
    const target = buildTarget(
      {
        ...form,
        kind: 'custom',
        baseUrl: ' https://user:pass@relay.example.com/v1 ',
        key: ' sk-test ',
      },
      undefined
    )
    expect(target).toMatchObject({
      kind: 'custom',
      key: 'sk-test',
      name: 'relay.example.com',
    })
  })

  test.each([
    { name: 'no channel is chosen', change: {} },
    { name: 'the model is empty', change: { model: ' ' } },
    {
      name: 'the URL is incomplete',
      change: { kind: 'custom' as const, baseUrl: 'relay', key: 'sk' },
    },
    {
      name: 'the key is missing',
      change: { kind: 'custom' as const, baseUrl: 'https://relay.example.com' },
    },
  ])('cannot start while $name', ({ change }) => {
    expect(buildTarget({ ...form, ...change }, undefined)).toBeNull()
  })
})
