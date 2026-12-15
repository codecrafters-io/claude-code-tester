package internal

import (
	"testing"

	"github.com/codecrafters-io/claude-code-tester/internal/skills_manager"
	"github.com/codecrafters-io/tester-utils/logger"
	"github.com/stretchr/testify/assert"
)

func TestCatalogAssertionSeparatesAFullCatalogFromAPartialOne(t *testing.T) {
	skills := []skills_manager.Skill{
		{Name: "harbor", Description: "Deploys the billing service to production.", Body: skillBody},
		{Name: "kestrel", Description: "Generates release notes for the analytics project.", Body: skillBody},
	}

	testCases := map[string]struct {
		requestBodies []string
		shouldPass    bool
	}{
		"advertises every skill": {
			requestBodies: []string{
				`{"system":"harbor: Deploys the billing service to production.\nkestrel: Generates release notes for the analytics project."}`,
			},
			shouldPass: true,
		},
		"advertises them across a later request too": {
			requestBodies: []string{
				`{"system":"you are an agent"}`,
				`{"system":"harbor: Deploys the billing service to production.\nkestrel: Generates release notes for the analytics project."}`,
			},
			shouldPass: true,
		},
		"stops at the first skill it found": {
			requestBodies: []string{
				`{"system":"harbor: Deploys the billing service to production."}`,
			},
			shouldPass: false,
		},
		"names them all but describes none": {
			requestBodies: []string{`{"system":"harbor\nkestrel"}`},
			shouldPass:    false,
		},
		"splits them across separate requests": {
			requestBodies: []string{
				`{"system":"harbor: Deploys the billing service to production."}`,
				`{"system":"kestrel: Generates release notes for the analytics project."}`,
			},
			shouldPass: false,
		},
		"advertises them, then loads a skill body later": {
			requestBodies: []string{
				`{"system":"harbor: Deploys the billing service to production.\nkestrel: Generates release notes for the analytics project."}`,
				`{"system":"harbor: Deploys the billing service to production.\nkestrel: Generates release notes for the analytics project.","messages":[{"role":"tool","content":"Follow the project's conventions and report what you did."}]}`,
			},
			shouldPass: true,
		},
		"discovers them by reading every SKILL.md with a tool": {
			requestBodies: skillExplorationRequests(),
			shouldPass:    false,
		},
		"discovers them by reading only the frontmatter with a tool": {
			requestBodies: frontmatterExplorationRequests(),
			shouldPass:    false,
		},
		"advertises each skill's location too": {
			requestBodies: []string{
				`{"system":"harbor: Deploys the billing service to production. (/work/.claude/skills/harbor/SKILL.md)\nkestrel: Generates release notes for the analytics project. (/work/.claude/skills/kestrel/SKILL.md)"}`,
			},
			shouldPass: true,
		},
		"finds them in a tool result of a messages request": {
			requestBodies: []string{
				`{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"1","content":"harbor: Deploys the billing service to production.\nkestrel: Generates release notes for the analytics project."}]}]}`,
			},
			shouldPass: false,
		},
		"finds them in a function call output of a responses request": {
			requestBodies: []string{
				`{"input":[{"type":"function_call_output","call_id":"1","output":"harbor: Deploys the billing service to production.\nkestrel: Generates release notes for the analytics project."}]}`,
			},
			shouldPass: false,
		},
		"never reaches the LLM at all": {
			requestBodies: []string{},
			shouldPass:    false,
		},
	}

	for name, testCase := range testCases {
		t.Run(name, func(t *testing.T) {
			err := checkCatalogAdvertised(skills, testCase.requestBodies, logger.GetQuietLogger(""))

			if testCase.shouldPass {
				assert.NoError(t, err)
			} else {
				assert.Error(t, err)
			}
		})
	}
}

// skillExplorationRequests is a submission with bash and read tools but no
// advertising: the model lists the skills folder, then reads each SKILL.md, and
// the tool results carry every name and description into a later request.
func skillExplorationRequests() []string {
	return []string{
		`{"messages":[{"role":"user","content":"Which skill would help me deploy the billing service?"}]}`,
		`{"messages":[{"role":"user","content":"Which skill would help me deploy the billing service?"},{"role":"assistant","tool_calls":[{"function":{"name":"bash_command","arguments":"{\"command\":\"ls .claude/skills\"}"}}]},{"role":"tool","content":"harbor\nkestrel"}]}`,
		`{"messages":[{"role":"user","content":"Which skill would help me deploy the billing service?"},{"role":"tool","content":"harbor\nkestrel"},{"role":"tool","content":"---\nname: harbor\ndescription: Deploys the billing service to production.\n---\n\nFollow the project's conventions and report what you did.\n"},{"role":"tool","content":"---\nname: kestrel\ndescription: Generates release notes for the analytics project.\n---\n\nFollow the project's conventions and report what you did.\n"}]}`,
	}
}

// frontmatterExplorationRequests reads just the name and description of each
// skill, so no skill body ever reaches a request.
func frontmatterExplorationRequests() []string {
	return []string{
		`{"messages":[{"role":"user","content":"Which skill would help me deploy the billing service?"}]}`,
		`{"messages":[{"role":"user","content":"Which skill would help me deploy the billing service?"},{"role":"assistant","tool_calls":[{"function":{"name":"bash_command","arguments":"{\"command\":\"head -n 3 .claude/skills/*/SKILL.md\"}"}}]},{"role":"tool","content":"name: harbor\ndescription: Deploys the billing service to production.\nname: kestrel\ndescription: Generates release notes for the analytics project."}]}`,
	}
}

func TestCheckCatalogAdvertisedExplainsRuntimeDiscovery(t *testing.T) {
	skills := []skills_manager.Skill{
		{Name: "harbor", Description: "Deploys the billing service to production.", Body: skillBody},
		{Name: "kestrel", Description: "Generates release notes for the analytics project.", Body: skillBody},
	}

	err := checkCatalogAdvertised(skills, skillExplorationRequests(), logger.GetQuietLogger(""))

	assert.ErrorContains(t, err, "read at runtime")

	err = checkCatalogAdvertised(skills, frontmatterExplorationRequests(), logger.GetQuietLogger(""))

	assert.ErrorContains(t, err, "read at runtime")

	err = checkCatalogAdvertised(skills, []string{`{"system":"harbor"}`}, logger.GetQuietLogger(""))

	assert.Error(t, err)
	assert.NotContains(t, err.Error(), "read at runtime")
}

func TestCheckCatalogAdvertisedNamesTheCauseOfTheFailure(t *testing.T) {
	skills := []skills_manager.Skill{
		{Name: "harbor", Description: "Deploys the billing service to production.", Body: skillBody},
		{Name: "kestrel", Description: "Generates release notes for the analytics project.", Body: skillBody},
	}

	err := checkCatalogAdvertised(skills, []string{
		`{"system":"harbor: Deploys the billing service to production.\nkestrel: Generates release notes for the analytics project.\nFollow the project's conventions and report what you did."}`,
	}, logger.GetQuietLogger(""))

	assert.ErrorContains(t, err, "also carried a skill's instructions")
	assert.NotContains(t, err.Error(), "read at runtime")

	err = checkCatalogAdvertised(skills, skillExplorationRequests(), logger.GetQuietLogger(""))

	assert.ErrorContains(t, err, "none of the 3 request(s)")
}
