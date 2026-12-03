# Проверенный пример: второй экран пульта теплицы

Пример целиком на демо-сессии «Убежище 76 — День Возрождения»: к пульту теплицы добавляется второй экран — лаборатория агронома, с переходами туда и обратно. Каждый вызов здесь проверен на этой версии приложения; вызовы идут по порядку и опираются на предыдущие.

Подстановки — как в `SKILL.md`: `{{authoringRevision}}`, `{{sessionRevision}}` и `{{facilityRevision}}` — поля `revisions` из последнего ответа. ID взяты из демо-сессии; в своей сессии бери их из `get_session_overview` и `get_terminal`.

Всё содержимое сессии видно в браузерах игроков: в записях лаборатории — только то, что агроном мог оставить на экране. Секреты сцены — в заметках карточки ведущего.

## 1. Прочитать сессию

Обзор даёт терминалы, группы и ревизии. В демо пульт теплицы — группа `vault-76-greenhouse` с одним терминалом `t_demo_hack_1`.

```json tool=get_session_overview expect=ok
{}
```

## 2. Создать терминал

Новый терминал сам образует свою группу. Взлом 0: лаборатория открыта тем, кто уже прошёл к пульту.

```json tool=apply_authoring_changes expect=ok
{
  "basedOnAuthoringRevision": "{{authoringRevision}}",
  "label": "Лаборатория теплицы",
  "changes": [
    {"putTerminal": {"terminal": {
      "id": "t_greenhouse_lab",
      "name": "Лаборатория агронома — теплица Убежища 76",
      "hackLevel": 0,
      "introText": "ЛАБОРАТОРИЯ ТЕПЛИЦЫ\nОБРАЗЦЫ НЕ ВЫНОСИТЬ"
    }}},
    {"putNode": {"terminalId": "t_greenhouse_lab", "node": {
      "id": "n_lab_samples",
      "name": "ОБРАЗЦЫ СПОР",
      "folder": {"children": [
        {"id": "n_lab_sample_1", "name": "ОБРАЗЕЦ 1", "entry": {"description": "Споры с листьев томатов. Рост замедлен фильтрами."}},
        {"id": "n_lab_sample_2", "name": "ОБРАЗЕЦ 2", "entry": {"description": "Споры из воздуховода. Рост ускоряется при влажности выше 80 %."}}
      ]}
    }}},
    {"putNode": {"terminalId": "t_greenhouse_lab", "node": {
      "id": "n_lab_humidity",
      "name": "Показать влажность",
      "command": {"text": "ВЛАЖНОСТЬ: 86 %\nНОРМА: 60–70 %"}
    }}}
  ]
}
```

## 3. Добавить терминал к пульту теплицы

`replace_terminal_groups` заменяет весь список групп, поэтому перечисли все группы, а не только изменённую. Отдельную группу нового терминала не указывай: он переходит в группу теплицы.

```json tool=replace_terminal_groups expect=ok
{
  "basedOnSessionRevision": "{{sessionRevision}}",
  "terminalGroups": [
    {"id": "vault-76-overseer-console", "name": "Центральный терминал Смотрителя 76", "terminalIds": ["t_demo1", "t_demo2"]},
    {"id": "vault-76-greenhouse", "name": "Терминал теплицы 76", "terminalIds": ["t_demo_hack_1", "t_greenhouse_lab"]},
    {"id": "vault-76-freight-lift", "name": "Терминал грузового лифта Г-2", "terminalIds": ["t_demo_hack_2"]},
    {"id": "vault-76-outer-security", "name": "Терминал внешнего поста 76", "terminalIds": ["t_demo_hack_3"]},
    {"id": "atlas-76-relay", "name": "Терминал ретранслятора АТЛАС-76", "terminalIds": ["t_demo_hack_4"]}
  ]
}
```

## 4. Переходы в обе стороны

Теперь оба терминала в одной группе, и команды `terminalTransition` между ними работают. Обратный переход нужен, чтобы игроки могли вернуться не только кнопкой «НАЗАД».

```json tool=apply_authoring_changes expect=ok
{
  "basedOnAuthoringRevision": "{{authoringRevision}}",
  "label": "Переходы в лабораторию теплицы",
  "changes": [
    {"putNode": {"terminalId": "t_demo_hack_1", "node": {
      "id": "n_greenhouse_open_lab",
      "name": "Открыть лабораторию",
      "command": {"terminalTransition": {"targetTerminalId": "t_greenhouse_lab"}}
    }}},
    {"putNode": {"terminalId": "t_greenhouse_lab", "node": {
      "id": "n_lab_back",
      "name": "Вернуться к пульту агронома",
      "command": {"terminalTransition": {"targetTerminalId": "t_demo_hack_1"}}
    }}}
  ]
}
```

## 5. Посмотреть и проверить

```json tool=preview_terminal expect=ok
{
  "terminalId": "t_greenhouse_lab",
  "basedOnAuthoringRevision": "{{authoringRevision}}",
  "basedOnFacilityRevision": "{{facilityRevision}}"
}
```

```json tool=check_session expect=ok
{}
```

## 6. Удаление ждёт ведущего

Любой шаг с удалением ведущий подтверждает в диалоге или на карточке Смотрителя. Если он отказал, исход — `DECLINED`, ничего не изменилось; сообщи об этом и не повторяй без его просьбы.

```json tool=apply_authoring_changes expect=ok
{
  "basedOnAuthoringRevision": "{{authoringRevision}}",
  "label": "Убрать второй образец",
  "changes": [
    {"deleteNode": {"terminalId": "t_greenhouse_lab", "nodeId": "n_lab_sample_2"}}
  ]
}
```

## Ошибки, которые стоит узнавать

Группы, которые разрывают переход между терминалами, Смотритель отклоняет: лаборатория в отдельной группе потеряла бы переход с пульта агронома.

```json tool=replace_terminal_groups expect=REJECTED
{
  "basedOnSessionRevision": "{{sessionRevision}}",
  "terminalGroups": [
    {"id": "vault-76-overseer-console", "name": "Центральный терминал Смотрителя 76", "terminalIds": ["t_demo1", "t_demo2"]},
    {"id": "vault-76-greenhouse", "name": "Терминал теплицы 76", "terminalIds": ["t_demo_hack_1"]},
    {"id": "greenhouse_lab", "name": "Лаборатория теплицы", "terminalIds": ["t_greenhouse_lab"]},
    {"id": "vault-76-freight-lift", "name": "Терминал грузового лифта Г-2", "terminalIds": ["t_demo_hack_2"]},
    {"id": "vault-76-outer-security", "name": "Терминал внешнего поста 76", "terminalIds": ["t_demo_hack_3"]},
    {"id": "atlas-76-relay", "name": "Терминал ретранслятора АТЛАС-76", "terminalIds": ["t_demo_hack_4"]}
  ]
}
```

Папки, в которую кладут узел, нет — шаг не применяется:

```json tool=apply_authoring_changes expect=NOT_FOUND
{
  "basedOnAuthoringRevision": "{{authoringRevision}}",
  "label": "Третий образец",
  "changes": [
    {"putNode": {"terminalId": "t_greenhouse_lab", "parentId": "n_lab_archive", "node": {
      "id": "n_lab_sample_3",
      "name": "ОБРАЗЕЦ 3",
      "entry": {"description": "Споры с фильтра вентиляции."}
    }}}
  ]
}
```
