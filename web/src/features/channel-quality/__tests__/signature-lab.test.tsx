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
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, test, vi } from 'vitest'

import { formatTimestampToDate } from '@/lib/format'

import { SignatureLab } from '../components/signature-lab'
import type {
  Forgery,
  QualityState,
  SignatureSample,
  SignatureState,
} from '../types'

function sample(name: string, state: SignatureState): SignatureSample {
  return { name, state, reason: `why ${state}` }
}

function state(
  samples: SignatureSample[],
  forgeries: Forgery[] = []
): QualityState {
  return {
    phase: 'done',
    subject: null,
    plan: ['sig_fresh', 'sig_verify', 'sig_binding'],
    running: [],
    report: null,
    checks: {
      sig_fresh: {
        id: 'sig_fresh',
        domain: 'signature',
        weight: 10,
        status: 'fail',
        metrics: { samples },
      },
      sig_verify: {
        id: 'sig_verify',
        domain: 'signature',
        weight: 12,
        status: 'fail',
        metrics: { forgeries },
      },
    },
  }
}

const renderLab = (value: QualityState, onSelect = vi.fn()) =>
  render(<SignatureLab state={value} onSelect={onSelect} />)

test('every issued signature says what it proved to be, and why', () => {
  renderLab(
    state([
      sample('First request', 'fresh'),
      sample('Same request again', 'reused'),
      sample('Streamed request', 'bad'),
      sample('Second model', 'missing'),
    ])
  )
  const rows = within(
    screen.getByRole('list', { name: 'Signatures issued' })
  ).getAllByRole('listitem')
  expect(rows.map((row) => row.textContent)).toEqual([
    '1. First requestwhy freshFreshly signed',
    '2. Same request againwhy reusedReused signature',
    '3. Streamed requestwhy badBad signature',
    '4. Second modelwhy missingNo signature',
  ])
  expect(screen.getByText('Reused signature × 1')).toBeVisible()
})

test('a signature that states its model and signing time shows both', () => {
  renderLab(
    state([
      {
        ...sample('First request', 'reused'),
        signature: {
          digest: '22060422b984',
          preview: 'EoIGCqQB',
          characters: 1036,
          bytes: 775,
          format: 'native',
          model: 'claude-opus-4-8',
          signed_at: 1796658437,
          sealed: 522,
          entropy: 7.55,
          repeated: false,
          fields: [],
        },
      },
    ])
  )
  const row = within(
    screen.getByRole('list', { name: 'Signatures issued' })
  ).getByRole('listitem')
  expect(within(row).getByText('claude-opus-4-8')).toBeVisible()
  expect(
    within(row).getByText(
      `Signed at ${formatTimestampToDate(1796658437, 'seconds')}`
    )
  ).toBeVisible()
})

test('every bad signature sent says what the upstream did with it', () => {
  renderLab(
    state(
      [sample('First request', 'fresh')],
      [
        { name: 'One bit flipped', outcome: 'refused', status: 400 },
        { name: 'Cut in half', outcome: 'stripped', status: 200 },
        { name: 'Random bytes', outcome: 'accepted', status: 200 },
        { name: 'No signature sent', outcome: 'unknown', status: 0 },
      ]
    )
  )
  const rows = within(
    screen.getByRole('list', { name: 'Bad signatures sent' })
  ).getAllByRole('listitem')
  expect(rows.map((row) => row.textContent)).toEqual([
    'One bit flippedRefused as it should beHTTP 400',
    'Cut in halfSilently strippedHTTP 200',
    'Random bytesLet throughHTTP 200',
    'No signature sentUndeterminedHTTP –',
  ])
})

test('each stage opens its evidence once it has a result', async () => {
  const onSelect = vi.fn()
  renderLab(state([sample('First request', 'fresh')]), onSelect)
  const buttons = screen.getAllByRole('button')
  expect(buttons).toHaveLength(3)
  // Conversation binding has no result yet.
  expect(buttons[2]).toBeDisabled()

  await userEvent.click(buttons[1])
  expect(onSelect).toHaveBeenCalledExactlyOnceWith('sig_verify')
})

test('nothing is shown when signatures are not tested', () => {
  const { container } = renderLab({ ...state([]), plan: ['iq'] })
  expect(container).toBeEmptyDOMElement()
})
