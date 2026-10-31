package utils

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func Test_parse(t *testing.T) {
	const input = `
	<artefact name="travel-agent-upsert.json" contentType="application/json">
	{
	  "name": "travel-agent-upsert",
	  "steps": []
	}
	</artefact>
	some more words
	<artefact name="travel-agent-upsert.json" contentType="application/json">
	{
	  "name": "travel-agent-upsert",
	  "steps": []
	}
	</artefact>
	`

	tokens, err := Extract(input)
	require.NoError(t, err)
	require.Len(t, tokens, 7)

	assert.Equal(t, ArtefactTypeCodeStart, tokens[0].Type)
	assert.Equal(t, "travel-agent-upsert.json", tokens[0].Metadata["name"])
	assert.Equal(t, "application/json", tokens[0].Metadata["contentType"])

	assert.Equal(t, ArtefactTypeText, tokens[1].Type)
	assert.Contains(t, tokens[1].Content, `"name": "travel-agent-upsert"`)

	assert.Equal(t, ArtefactTypeCodeEnd, tokens[2].Type)
	assert.Equal(t, ArtefactTypeText, tokens[3].Type)
	assert.Equal(t, "some more words\n\t", tokens[3].Content)
}
