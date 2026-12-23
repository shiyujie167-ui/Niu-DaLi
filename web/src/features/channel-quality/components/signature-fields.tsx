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
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import { formatTimestampToDate } from '@/lib/format'

import { SIGNING_TIME_FIELD, STATE_META } from '../constants'
import type { CheckItem, ReplyClock, ThinkingSignature } from '../types'
import { StateIcon } from './check-state'

interface FieldValue {
  item: CheckItem
  /** The signatures that have this value. */
  names: string[]
}

function FieldValueLabel(props: { value: FieldValue; showNames: boolean }) {
  const { t } = useTranslation()
  const { item } = props.value
  const signedAt = item.name === SIGNING_TIME_FIELD && Number(item.actual)
  return (
    <span className='flex items-center gap-1.5'>
      {item.status === 'skip' ? (
        <span className='text-muted-foreground'>{t('Encrypted')}</span>
      ) : (
        <>
          <StateIcon state={item.status} />
          <span className='sr-only'>{t(STATE_META[item.status].labelKey)}</span>
          <code>
            {signedAt ? formatTimestampToDate(signedAt) : item.actual}
          </code>
        </>
      )}
      {props.showNames && (
        <span className='text-muted-foreground'>
          {props.value.names.join(' ')}
        </span>
      )}
    </span>
  )
}

/** The readable fields of signatures next to those of genuine ones. */
export function SignatureFieldTable(props: {
  signatures: { name: string; signature: ThinkingSignature }[]
}) {
  const { t } = useTranslation()
  // Signatures mostly agree, so each value is listed once with its signatures.
  const rows = new Map<string, FieldValue[]>()
  for (const { name, signature } of props.signatures) {
    for (const item of signature.matches ?? []) {
      const values = rows.get(item.name) ?? []
      const known = values.find(
        (value) =>
          value.item.status === item.status && value.item.actual === item.actual
      )
      if (known) known.names.push(name)
      else values.push({ item, names: [name] })
      rows.set(item.name, values)
    }
  }
  if (rows.size === 0) return null
  return (
    <section>
      <h4 className='text-muted-foreground mb-1 text-xs'>
        {t('Fields compared with genuine signatures')}
      </h4>
      <Table aria-label={t('Fields compared with genuine signatures')}>
        <TableHeader>
          <TableRow>
            <TableHead>{t('Field')}</TableHead>
            <TableHead>{t('Expected')}</TableHead>
            <TableHead>{t('Actual')}</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody className='[&>tr]:h-9'>
          {[...rows].map(([name, values]) => {
            const expected = values.find((value) => value.item.expected)?.item
              .expected
            return (
              <TableRow key={name}>
                <TableCell className='whitespace-normal'>{t(name)}</TableCell>
                <TableCell className='text-muted-foreground text-xs'>
                  {name === SIGNING_TIME_FIELD && expected ? (
                    t('During the request')
                  ) : (
                    <code>{expected || '–'}</code>
                  )}
                </TableCell>
                <TableCell className='text-xs whitespace-normal'>
                  <div className='flex flex-wrap gap-x-4 gap-y-1'>
                    {values.map((value) => (
                      <FieldValueLabel
                        key={value.names[0]}
                        value={value}
                        showNames={value.names.length < props.signatures.length}
                      />
                    ))}
                  </div>
                </TableCell>
              </TableRow>
            )
          })}
        </TableBody>
      </Table>
    </section>
  )
}

/** When each reply says it was made, counted from when it was asked for. */
export function ReplyClockTable(props: { clocks: ReplyClock[] }) {
  const { t } = useTranslation()
  if (props.clocks.length === 0) return null
  const after = (clock: ReplyClock, time: number | undefined) => {
    if (!time) return '–'
    const seconds = (time - clock.sent_at) / 1000
    return `${seconds < 0 ? '−' : '+'}${Math.abs(seconds).toFixed(1)} s`
  }
  return (
    <section>
      <h4 className='text-muted-foreground mb-1 text-xs'>
        {t('Times in the replies, counted from the request')}
      </h4>
      <Table aria-label={t('Times in the replies, counted from the request')}>
        <TableHeader>
          <TableRow>
            <TableHead>{t('Request sent')}</TableHead>
            <TableHead className='text-end'>{t('Message id made')}</TableHead>
            <TableHead className='text-end'>{t('f21 signed')}</TableHead>
            <TableHead className='text-end'>{t('Reply complete')}</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody className='[&>tr]:h-9'>
          {props.clocks.map((clock, index) => (
            <TableRow
              // oxlint-disable-next-line react/no-array-index-key -- Requests can share a name and a time, and their order never changes.
              key={index}
            >
              <TableCell>
                <span className='flex items-center gap-1.5'>
                  <StateIcon state={clock.status} />
                  <span className='sr-only'>
                    {t(STATE_META[clock.status].labelKey)}
                  </span>
                  <span className='text-xs'>
                    {formatTimestampToDate(clock.sent_at, 'milliseconds')}
                  </span>
                </span>
              </TableCell>
              <TableCell className='text-end text-xs'>
                {after(clock, clock.message_at)}
              </TableCell>
              <TableCell className='text-end text-xs'>
                {after(clock, clock.signed_at)}
              </TableCell>
              <TableCell className='text-end text-xs'>
                {after(clock, clock.received_at)}
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </section>
  )
}
