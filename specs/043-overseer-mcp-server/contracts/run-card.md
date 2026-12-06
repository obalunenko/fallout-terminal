# Contract: Run Card

**Feature**: [043](../spec.md) | **Requirements**: FR-043, FR-044 | **Renderer**: `internal/agent/runcard`

A run card is a GM-only Markdown document. Rendering is deterministic, so the same session, player configuration, header, and notes always produce the same bytes (golden tests on the demo sessions). Text is Russian. Identifiers appear in backticks next to display names so the GM can match them in the Overseer.

## Structure

```markdown
<run_card_header, verbatim — for example YAML front matter required by the campaign>

# Карточка показа: <session name>

> Только для мастера. Не показывайте игрокам.

## Запуск
- Player-config: `<relative reference>` — <N> персонажей
- Трансляция: «Начать трансляцию», затем «Сделать активным» для стартового терминала
- Адрес для игроков: локальный адрес из верхней панели Overseer
- Управляющий: первый подключившийся игрок с персонажем; передача — «СДЕЛАТЬ УПРАВЛЯЮЩИМ»

## Терминалы
### <terminal name> (`<id>`) — группа «<group name>», взлом <level>
- Как попасть: <«активирует мастер» | «переход из „<source>“ командой „<command>“»>
- Команды, требующие решения мастера:
  - «<command name>» — запрос: «<confirmation text>»; после одобрения: <effects>
- Переходы: «<command>» → «<target terminal>»; возврат: <root return>

## Объект
### <device name> (`<id>`) — <kind>
- Состояния: <state list>, начальное — <initial>
- Переходы: <name>: <from> → <to>; условия: <preconditions>; запускают: <commands, programs>
### Неисправности
- <condition name> (`<id>`): блокирует <capabilities> <where: «на терминале «<terminal>»» for a terminal-scoped fault; for a device-scoped one, the terminals the coordinator applies its blocks to, those whose content refers to the device (a visibility or availability condition, a name or text variant, or a command whose transitions or recovery program change it): «на терминале «<terminal>» (его меню связано с устройством «<device>»)», «на терминалах «<terminal>», «<terminal>» (их меню связано с устройством «<device>»)», or «ни на одном терминале: ни одно меню не связано с устройством «<device>»»>; восстановление: <paths or «нет — тупик»>

## Запасной вариант без приложения или сети
- Зачитать записи вслух по этой карточке; решения мастера применять вручную по разделу «Команды».

<run_card_notes, each as «## <title>» plus markdown verbatim, in the order given>
```

## Rules

- Every command appears under «Команды, требующие решения мастера», because every command a player selects waits for the GM's decision in play: a command with `stateChange`, `terminalTransition`, or a facility action with its confirmation text and every effect, and an ordinary command with «Выполнить команду?» and «ничего, кроме вывода команды». This is the 100% coverage SC-005 measures.
- Every device transition and every diagnostic condition of the session appears under «Объект».
- A condition that blocks a capability and has no recovery that resolves is marked «нет — тупик». A recovery resolves when it names an existing transition or recovery program, or when it is the Overseer's private action (`privateOverseerAction: true`), which the Overseer always offers. It matches the `UNRECOVERABLE_BLOCK` problem of `check_session`.
- The renderer escapes no Markdown in the header or notes, which are verbatim. It escapes generated display names for Markdown emphasis characters.
- The session JSON never contains run-card text (FR-044). A test checks that the session file bytes after the pack equal `domain.EncodeSession` of the canonical session, and that no header or note text appears in them.
- A pack is never rendered without a linked player configuration, because the missing player configuration is a check problem (FR-041, FR-047).
