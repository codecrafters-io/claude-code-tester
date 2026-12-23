package internal

import (
	"encoding/json"
	"fmt"

	"github.com/codecrafters-io/claude-code-tester/internal/assertions/request_assertion"
	"github.com/codecrafters-io/claude-code-tester/internal/assertions/string_assertion"
	"github.com/codecrafters-io/claude-code-tester/internal/settings_manager"
	"github.com/codecrafters-io/claude-code-tester/internal/skills_manager"
	"github.com/codecrafters-io/claude-code-tester/internal/test_cases"
	"github.com/codecrafters-io/claude-code-tester/internal/workspace_manager"
	"github.com/codecrafters-io/claude-code-tester/proxy_server"
	"github.com/codecrafters-io/tester-utils/logger"
	"github.com/codecrafters-io/tester-utils/random"
	"github.com/codecrafters-io/tester-utils/test_case_harness"
)

func testSkillsAdvertise(stageHarness *test_case_harness.TestCaseHarness) error {
	requestRecorder := proxy_server.StartProxyServer(stageHarness)
	settings_manager.InitializeBypassPermissionSettings(stageHarness)
	stageHarness.Executable.TimeoutInMilliseconds = 30 * 1000
	stageLogger := stageHarness.Logger

	workspaceManager := workspace_manager.NewWorkspaceManager()
	workspaceManager.BootstrapExecutableWorkspace(stageHarness)

	skillCount := random.RandomInt(2, 5) // 2, 3 or 4
	names := skills_manager.RandomNames(skillCount)
	topics := skills_manager.RandomDescriptionTopics(skillCount)

	skills := make([]skills_manager.Skill, skillCount)

	for i := range skills {
		skills[i] = skills_manager.Skill{
			Name:        names[i],
			Description: topics[i].Description,
			Body:        skillBody,
		}
	}

	skills_manager.Seed(workspaceManager, skills, stageLogger)

	// Assertion 1: the model can use a description it was never given the name for.
	//
	// The target skill's description never mentions its own name, so answering
	// this correctly is only possible if the description reached the prompt.
	targetIndex := random.RandomInt(0, skillCount)
	targetSkill := skills[targetIndex]

	stageLogger.Infof("Checking that the model can match a task to %q using its description", targetSkill.Name)

	// No name is a substring of another, so the right name appearing and every
	// other name staying out is the verdict, whatever the model wraps around it.
	nameAssertions := []string_assertion.StringAssertion{
		string_assertion.ContainsAllAssertion{ExpectedValues: []string{targetSkill.Name}},
	}

	for i, skill := range skills {
		if i != targetIndex {
			nameAssertions = append(nameAssertions, string_assertion.DoesNotContainAssertion{UnexpectedValue: skill.Name})
		}
	}

	matchTestCase := test_cases.NonInteractiveTestCase{
		InputPrompt:      topics[targetIndex].Question,
		ExpectedExitCode: 0,
		StdoutAssertion:  string_assertion.AllOfAssertion{Assertions: nameAssertions},
	}

	if err := matchTestCase.Run(stageHarness); err != nil {
		return err
	}

	// Assertion 2: every skill was advertised, not just the one that matched.
	stageLogger.Infof("Checking that all %d skills reached the request", skillCount)

	return checkCatalogAdvertised(skills, requestRecorder.RequestBodies(), stageLogger)
}

func checkCatalogAdvertised(skills []skills_manager.Skill, requestBodies []string, stageLogger *logger.Logger) error {
	assertion := catalogAssertion(skills)
	upFrontRequestBodies := requestsBeforeAnyToolResult(requestBodies)

	if err := assertion.Run(upFrontRequestBodies, stageLogger); err == nil {
		return nil
	}

	// Counting every request keeps the message honest about what was sent, even
	// though only the ones before a tool result were eligible.
	failure := fmt.Errorf("Expected to find %s in a request sent before any tool result, but none of the %d request(s) sent to the LLM matched", assertion.Description(), len(requestBodies))

	switch {
	case catalogReached(skills, upFrontRequestBodies):
		return fmt.Errorf("%w. A request that advertises the skills also carried a skill's instructions. Advertise only the name and description of each skill, and leave the instructions until the model asks for a skill", failure)
	case catalogReached(skills, requestBodies):
		return fmt.Errorf("%w. Every skill's name and description only reached the LLM after a tool result, which means the skill files were read at runtime (for example with the bash or read tool) instead of being advertised. Add the name and description of every skill to the prompt up front, without reading SKILL.md files", failure)
	}

	return failure
}

// catalogReached reports whether some request carries every name and
// description, whatever else it holds.
func catalogReached(skills []skills_manager.Skill, requestBodies []string) bool {
	expectedValues := make([]string, 0, len(skills)*2)

	for _, skill := range skills {
		expectedValues = append(expectedValues, skill.Name, skill.Description)
	}

	return request_assertion.SomeRequestAssertion{ExpectedValues: expectedValues}.Run(requestBodies, logger.GetQuietLogger("")) == nil
}

// skillBody is the same for every skill on purpose: it is what separates a
// request that advertises the catalog from one that carries the files. The
// catalog is only names and descriptions, so a request that also holds this text
// got more than that out of a SKILL.md.
const skillBody = "Follow the project's conventions and report what you did."

// skillBodyMarker is the part of skillBody that can't be altered by JSON escaping.
const skillBodyMarker = "report what you did"

// requestsBeforeAnyToolResult keeps the requests that carry no tool output.
//
// Advertising happens up front, so the request that carries the catalog is sent
// before the model has run anything. Once a tool result is in the conversation,
// every name and description in it may have come from that result, whether the
// model read whole SKILL.md files or just their frontmatter with head or grep.
// Telling the two apart by the file paths in the request would fail catalogs
// that list each skill's location, which is a legitimate way to advertise.
func requestsBeforeAnyToolResult(requestBodies []string) []string {
	kept := make([]string, 0, len(requestBodies))

	for _, requestBody := range requestBodies {
		if !bodyHasToolResult(requestBody) {
			kept = append(kept, requestBody)
		}
	}

	return kept
}

// bodyHasToolResult reuses the proxy's recognition of tool results across the
// chat completions, messages and responses shapes. A body that isn't a JSON
// object is treated as having none.
func bodyHasToolResult(requestBody string) bool {
	var request map[string]json.RawMessage

	if err := json.Unmarshal([]byte(requestBody), &request); err != nil {
		return false
	}

	return hasToolResult(request)
}

// catalogAssertion separates a submission that advertises the whole catalog from
// one that advertises part of it. Matching a task only proves the skill it
// matched was there, and a program that finds one skill and stops would pass
// that whenever the one it found is the one asked about.
//
// This reads the request rather than the answer, because the model has no reason
// to recite a catalog it wasn't asked about. Asking it to count them instead puts
// the stage at the mercy of how it words a number.
//
// Callers pass only requests sent before any tool result (see
// requestsBeforeAnyToolResult), and a request that also carries a skill body is
// excluded: the catalog is only names and descriptions.
func catalogAssertion(skills []skills_manager.Skill) request_assertion.SomeRequestAssertion {
	expectedValues := make([]string, 0, len(skills)*2)

	for _, skill := range skills {
		expectedValues = append(expectedValues, skill.Name, skill.Description)
	}

	return request_assertion.SomeRequestAssertion{
		ExpectedValues:   expectedValues,
		UnexpectedValues: []string{skillBodyMarker},
	}
}
