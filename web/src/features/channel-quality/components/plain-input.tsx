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
import { Eye, EyeOff } from 'lucide-react'
import { type ComponentProps, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { Field, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from '@/components/ui/input-group'
import { cn } from '@/lib/utils'

/** Keeps browsers and password managers from filling in the console login. */
const NO_AUTOFILL = {
  autoComplete: 'off',
  autoCapitalize: 'off',
  spellCheck: false,
  'data-1p-ignore': true,
  'data-bwignore': true,
  'data-form-type': 'other',
  'data-lpignore': 'true',
} as const

type PlainFieldProps = ComponentProps<typeof Input> & {
  id: string
  label: string
  onValueChange: (value: string) => void
}

/** A labeled input that is never filled in by the browser. */
export function PlainField({
  label,
  onValueChange,
  ...input
}: PlainFieldProps) {
  return (
    <Field>
      <FieldLabel htmlFor={input.id}>{label}</FieldLabel>
      <Input
        {...NO_AUTOFILL}
        {...input}
        onChange={(event) => onValueChange(event.target.value)}
      />
    </Field>
  )
}

/**
 * A labeled input for a key. It hides the text by style: a password input next
 * to a text input would look like a login form, and be filled in as one.
 */
export function SecretField({
  label,
  onValueChange,
  ...input
}: PlainFieldProps) {
  const { t } = useTranslation()
  const [shown, setShown] = useState(false)
  const Icon = shown ? Eye : EyeOff
  return (
    <Field>
      <FieldLabel htmlFor={input.id}>{label}</FieldLabel>
      <InputGroup>
        <InputGroupInput
          {...NO_AUTOFILL}
          {...input}
          onChange={(event) => onValueChange(event.target.value)}
          className={cn(!shown && '[-webkit-text-security:disc]')}
        />
        <InputGroupAddon align='inline-end'>
          <InputGroupButton
            size='icon-xs'
            aria-label={shown ? t('Hide password') : t('Show password')}
            onClick={() => setShown(!shown)}
          >
            <Icon aria-hidden='true' />
          </InputGroupButton>
        </InputGroupAddon>
      </InputGroup>
    </Field>
  )
}
