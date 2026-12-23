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
import { useTranslation } from 'react-i18next'

import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from '@/components/ui/card'

import { SIGNATURE_META } from '../constants'
import type {
  CheckId,
  Forgery,
  QualityState,
  ReplyClock,
  SignatureSample,
  SignatureState,
} from '../types'
import { TonePill } from './check-state'
import { Pop } from './motion-primitives'
import { ReplyClockTable, SignatureFieldTable } from './signature-fields'
import { ForgeryGrid, SignatureLedger } from './signature-ledger'
import { SignaturePipeline } from './signature-pipeline'

/** What the states mean, shown until there are signatures to look at. */
const LEGEND: { state: SignatureState; hintKey: string }[] = [
  {
    state: 'fresh',
    hintKey:
      'Made for this request, accepted when replayed, and the upstream refuses forgeries',
  },
  {
    state: 'unproven',
    hintKey: 'New, but the upstream does not check signatures at all',
  },
  {
    state: 'reused',
    hintKey: 'Copied from another request, conversation or model',
  },
  { state: 'bad', hintKey: 'Refused by the upstream that issued it' },
]

export function SignatureLab(props: {
  state: QualityState
  onSelect: (id: CheckId) => void
}) {
  const { t } = useTranslation()
  const { checks, plan } = props.state
  if (!plan.includes('sig_fresh')) return null
  const samples = (checks.sig_fresh?.metrics?.samples ??
    []) as SignatureSample[]
  const forgeries = (checks.sig_verify?.metrics?.forgeries ?? []) as Forgery[]
  const clocks = (checks.sig_time?.metrics?.clocks ?? []) as ReplyClock[]
  const states = [...new Set(samples.map((sample) => sample.state))]

  return (
    <Card className='h-full'>
      <CardHeader>
        <CardTitle>{t('Signature lab')}</CardTitle>
        <CardDescription>
          {t(
            'Collects several signatures, replays each one unchanged, then sends bad ones that a real Claude backend must refuse.'
          )}
        </CardDescription>
      </CardHeader>
      <CardContent className='flex flex-1 flex-col gap-4'>
        <SignaturePipeline state={props.state} onSelect={props.onSelect} />
        {samples.length > 0 ? (
          <>
            <div className='flex flex-wrap gap-1.5'>
              {states.map((state, index) => (
                <Pop key={state} delay={index * 0.1}>
                  <TonePill
                    tone={SIGNATURE_META[state].tone}
                    label={`${t(SIGNATURE_META[state].labelKey)} × ${samples.filter((sample) => sample.state === state).length}`}
                  />
                </Pop>
              ))}
            </div>
            <SignatureLedger samples={samples} />
            {forgeries.length > 0 && <ForgeryGrid forgeries={forgeries} />}
            <SignatureFieldTable
              signatures={samples.flatMap((sample, index) =>
                sample.signature
                  ? [{ name: `#${index + 1}`, signature: sample.signature }]
                  : []
              )}
            />
            <ReplyClockTable clocks={clocks} />
          </>
        ) : (
          <dl className='grid flex-1 content-center gap-2.5 sm:grid-cols-2'>
            {LEGEND.map((entry) => (
              <div key={entry.state} className='rounded-lg border p-3'>
                <dt>
                  <TonePill
                    tone={SIGNATURE_META[entry.state].tone}
                    label={t(SIGNATURE_META[entry.state].labelKey)}
                  />
                </dt>
                <dd className='text-muted-foreground mt-1.5 text-xs leading-relaxed'>
                  {t(entry.hintKey)}
                </dd>
              </div>
            ))}
          </dl>
        )}
      </CardContent>
    </Card>
  )
}
