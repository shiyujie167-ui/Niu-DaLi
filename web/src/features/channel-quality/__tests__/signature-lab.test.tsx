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
  CheckItem,
  Forgery,
  QualityState,
  ReplyClock,
  SignatureSample,
  SignatureState,
} from '../types'

function sample(name: string, state: SignatureState): SignatureSample {
  return { name, state, reason: `why ${state}` }
}

function state(
  samples: SignatureSample[],
  forgeries: Forgery[] = [],
  clocks: ReplyClock[] = []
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
      sig_time: {
        id: 'sig_time',
        domain: 'signature',
        weight: 6,
        status: 'pass',
        metrics: { clocks },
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

const signature: NonNullable<SignatureSample['signature']> = {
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
}

const cells = (row: HTMLElement) =>
  [...row.children].map((cell) => cell.textContent)

test('a signature that states its model and signing time shows both', () => {
  renderLab(
    state([
      {
        ...sample('First request', 'reused'),
        signature,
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

test('the fields of every signature are held against genuine ones', () => {
  const fixed = (name: string, value: string): CheckItem => ({
    name,
    status: 'pass',
    expected: value,
    actual: value,
  })
  const signed = (matches: CheckItem[]): SignatureSample => ({
    ...sample('First request', 'fresh'),
    signature: { ...signature, matches },
  })
  renderLab(
    state([
      signed([
        fixed('f17: fixed value', '1'),
        {
          name: 'f21: signing time',
          status: 'fail',
          expected: '1796658430 … 1796658440',
          actual: '1796658437',
        },
        fixed('f22: fixed value', '2'),
      ]),
      sample('Second model', 'missing'),
      signed([
        { name: 'f17: fixed value', status: 'skip' },
        fixed('f22: fixed value', '2'),
      ]),
      signed([fixed('f17: fixed value', '1'), fixed('f22: fixed value', '2')]),
    ])
  )
  const [header, ...rows] = within(
    screen.getByRole('table', {
      name: 'Fields compared with genuine signatures',
    })
  ).getAllByRole('row')
  expect(cells(header)).toEqual(['Field', 'Expected', 'Actual'])
  // Values that differ carry the numbers of the signatures in the list above.
  expect(rows.map(cells)).toEqual([
    ['f17: fixed value', '1', 'Passed1#1 #4Encrypted#3'],
    [
      'f21: signing time',
      'During the request',
      `Failed${formatTimestampToDate(1796658437)}#1`,
    ],
    ['f22: fixed value', '2', 'Passed2'],
  ])
})

test('the times in a reply are counted from its request', () => {
  const sent = 1796658430_000
  renderLab(
    state(
      [sample('First request', 'fresh')],
      [],
      [
        {
          name: 'First request',
          sent_at: sent,
          message_at: sent + 480,
          signed_at: sent + 3000,
          received_at: sent + 3420,
          status: 'pass',
        },
        {
          name: 'Same request again',
          sent_at: sent,
          message_at: sent - 7_200_000,
          received_at: sent + 900,
          status: 'fail',
        },
      ]
    )
  )
  const [, ...rows] = within(
    screen.getByRole('table', {
      name: 'Times in the replies, counted from the request',
    })
  ).getAllByRole('row')
  const time = formatTimestampToDate(sent, 'milliseconds')
  expect(rows.map(cells)).toEqual([
    [`Passed${time}`, '+0.5 s', '+3.0 s', '+3.4 s'],
    [`Failed${time}`, '−7200.0 s', '–', '+0.9 s'],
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
