package mcp

import "context"

// instructions is the server/discover guidance Claude reads before it uses
// the tools (FR-011): the tool areas, what to do with a stale step or an
// unknown task, the confirmation rule, and the four playbooks. It stays
// under 3 000 characters.
const instructions = `Fallout Terminal — приложение ведущего (Смотритель, Overseer) для игр с терминалами Fallout на экранах игроков. Инструменты работают с сессией, открытой в Смотрителе, и проходят те же проверки, что и правки ведущего.

Области инструментов:
• Состояние и чтение: get_status, get_session_overview, get_terminal, get_facility, preview_terminal, inspect_dependencies, check_session.
• Живая игра: get_situation, list_player_actions, list_characters, wait_for_game_event, perform_live_action, change_character.
• Авторская работа: apply_authoring_changes (до 500 изменений в одном шаге от указанной ревизии), replace_terminal_groups.
• Файлы: open_session, create_session, open_player_config, create_player_config, write_handout_pack.

Начинай с get_status. Изменения опираются на ревизии: при исходе STALE перечитай состояние и собери шаг заново.
Если taskId неизвестен (задача устарела, приложение перезапущено, доступ выключен или ключ заменён), перечитай состояние через get_situation или get_status и не повторяй действие вслепую.

Подтверждение: действие ждёт решения ведущего, если оно меняет то, что игроки видят во время трансляции, что-либо удаляет или сбрасывает, запускает трансляцию, заменяет открытую сессию или перезаписывает файл. Ведущий отвечает в твоём диалоге или на карточке в Смотрителе. Исходы DECLINED, EXPIRED и WITHDRAWN — решения ведущего: сообщи о них и не повторяй действие молча.

Никогда не пиши реплики, мысли, чувства, решения или действия персонажей игроков.

Сценарии работы (playbooks):
• build-terminal-pack — собрать пакет терминалов и карточку ведущего к игре;
• run-live-game — вести живую игру вместе с ведущим;
• design-facility-scenario — спроектировать сценарий объекта: устройства, состояния, неисправности и восстановление;
• rehearse-session — проверить сессию перед игрой и составить план исправлений.`

// discoverResult is the server/discover result.
type discoverResult struct {
	resultBase
	SupportedVersions []string           `json:"supportedVersions"`
	Capabilities      serverCapabilities `json:"capabilities"`
	Instructions      string             `json:"instructions"`
	cacheable
}

// serverCapabilities are the capabilities the endpoint declares. resources
// is required by the skills extension, which serves playbook files through
// resources/read.
type serverCapabilities struct {
	Tools      toolsCapability     `json:"tools"`
	Resources  struct{}            `json:"resources"`
	Extensions map[string]struct{} `json:"extensions"`
}

type toolsCapability struct {
	ListChanged bool `json:"listChanged"`
}

func (h *Handler) discover(context.Context, *request) (result, error) {
	return &discoverResult{
		ResultType:        resultComplete,
		SupportedVersions: []string{ProtocolVersion},
		Capabilities: serverCapabilities{
			Tools:      toolsCapability{ListChanged: true},
			Extensions: map[string]struct{}{extensionSkills: {}, extensionTasks: {}},
		},
		Instructions: instructions,
		cacheable:    publicCache(),
	}, nil
}
