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

import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'

import { STATE_META } from '../constants'
import type { CheckStatus, ModelResult } from '../types'
import { StateIcon } from './check-state'
import { Rise } from './motion-primitives'

function StatusCell(props: { status: CheckStatus }) {
  const { t } = useTranslation()
  return (
    <TableCell>
      <StateIcon state={props.status} />
      <span className='sr-only'>{t(STATE_META[props.status].labelKey)}</span>
    </TableCell>
  )
}

/** The short audit of every model. */
export function ModelPanel(props: { models: ModelResult[] | undefined }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  if (!props.models || props.models.length === 0) return null
  return (
    <Rise>
      <Card className='h-full'>
        <CardHeader>
          <CardTitle>{t('Model availability')}</CardTitle>
        </CardHeader>
        <CardContent>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>{t('Model')}</TableHead>
                <TableHead className='text-end'>{t('Latency')}</TableHead>
                <TableHead className='text-end'>{t('Input tokens')}</TableHead>
                <TableHead>{t('Signature')}</TableHead>
                <TableHead>{t('Reasoning')}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {props.models.map((result) => (
                <TableRow key={result.model}>
                  <TableCell>
                    <span className='flex items-center gap-2'>
                      <StateIcon state={result.status} />
                      <span className='min-w-0'>
                        <code className='block text-xs'>{result.model}</code>
                        <span
                          title={result.error}
                          className='text-muted-foreground block max-w-64 truncate text-xs'
                        >
                          {result.error ||
                            (result.returned !== result.model &&
                              `→ ${result.returned}`)}
                        </span>
                      </span>
                    </span>
                  </TableCell>
                  <TableCell className='text-end text-xs tabular-nums'>
                    {result.available
                      ? `${formatNumber(result.latency_ms, locale)} ms`
                      : '–'}
                  </TableCell>
                  <TableCell className='text-end text-xs tabular-nums'>
                    {result.input_tokens
                      ? formatNumber(result.input_tokens, locale)
                      : '–'}
                  </TableCell>
                  <StatusCell status={result.signature} />
                  <StatusCell status={result.reasoning} />
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </CardContent>
      </Card>
    </Rise>
  )
}
