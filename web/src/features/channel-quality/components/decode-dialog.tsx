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
import { useMutation } from '@tanstack/react-query'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { Dialog } from '@/components/dialog'
import { Button } from '@/components/ui/button'
import { Field, FieldLabel } from '@/components/ui/field'
import { Textarea } from '@/components/ui/textarea'
import { handleServerError } from '@/lib/handle-server-error'

import { decodeSignatures } from '../api'
import type { ThinkingSignature } from '../types'
import { TonePill } from './check-state'
import { Rise } from './motion-primitives'
import { SignatureBarcode } from './signature-barcode'
import { SignatureFacts } from './signature-facts'
import { SignatureFieldTable } from './signature-fields'

function DecodedSignature(props: {
  signature: ThinkingSignature
  index: number
}) {
  const { t } = useTranslation()
  const { signature } = props
  return (
    <Rise delay={props.index * 0.08} className='rounded-lg border p-3'>
      <div className='flex flex-wrap items-center gap-3'>
        <SignatureBarcode digest={signature.digest} />
        <div className='min-w-48 flex-1'>
          <SignatureFacts signature={signature} />
          <div className='text-muted-foreground mt-0.5 text-xs tabular-nums'>
            {t('{{bytes}} encrypted bytes, {{bits}} bits of entropy per byte', {
              bytes: signature.sealed,
              bits: signature.entropy,
            })}
          </div>
        </div>
        {signature.repeated && (
          <TonePill tone='danger' label={t('Reused signature')} />
        )}
        {signature.format === 'invalid' && (
          <TonePill tone='danger' label={t('Bad signature')} />
        )}
        {signature.format === 'opaque' && (
          <TonePill tone='warning' label={t('Doubtful')} />
        )}
      </div>
      {signature.matches && (
        <div className='mt-3'>
          <SignatureFieldTable
            signatures={[{ name: signature.digest, signature }]}
          />
        </div>
      )}
      {signature.fields.length > 0 && (
        <details className='mt-2 text-xs'>
          <summary className='text-muted-foreground cursor-pointer'>
            {t('{{value}} fields', { value: signature.fields.length })}
          </summary>
          <ul className='bg-muted/50 mt-1.5 flex flex-col gap-0.5 rounded-lg p-2 font-mono'>
            {signature.fields.map((field, index) => (
              <li
                // oxlint-disable-next-line react/no-array-index-key -- A field can repeat, and the list never changes.
                key={index}
                className='flex gap-2'
              >
                <span className='w-12 shrink-0'>{field.path}</span>
                <span className='text-muted-foreground w-28 shrink-0'>
                  {field.kind} · {field.size}
                </span>
                <span className='min-w-0 break-all'>{field.value}</span>
              </li>
            ))}
          </ul>
        </details>
      )}
    </Rise>
  )
}

/** Reads pasted signatures without sending anything to an upstream. */
export function DecodeDialog(props: {
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  const { t } = useTranslation()
  const [text, setText] = useState('')
  const decode = useMutation({
    mutationFn: decodeSignatures,
    onError: handleServerError,
  })
  const signatures = decode.data
  return (
    <Dialog
      open={props.open}
      onOpenChange={props.onOpenChange}
      title={t('Decode signatures offline')}
      description={t(
        'Paste an API reply, an event stream or signatures. Their structure shows copies and made-up ones, but only Anthropic can prove one genuine.'
      )}
      footer={
        <Button
          disabled={!text.trim() || decode.isPending}
          onClick={() => decode.mutate(text)}
        >
          {t('Decode')}
        </Button>
      }
    >
      <div className='flex flex-col gap-3'>
        <Field>
          <FieldLabel htmlFor='quality-signature'>
            {t('Reply or signature')}
          </FieldLabel>
          <Textarea
            id='quality-signature'
            rows={6}
            spellCheck={false}
            value={text}
            onChange={(event) => setText(event.target.value)}
            className='max-h-60 font-mono text-xs break-all'
          />
        </Field>
        <div aria-live='polite' className='flex flex-col gap-2'>
          {signatures?.map((signature, index) => (
            <DecodedSignature
              // oxlint-disable-next-line react/no-array-index-key -- The same signature can be pasted twice.
              key={`${signature.digest}-${index}`}
              signature={signature}
              index={index}
            />
          ))}
          {signatures?.length === 0 && (
            <p className='text-muted-foreground text-sm'>
              {t('No signature found in the text')}
            </p>
          )}
        </div>
      </div>
    </Dialog>
  )
}
