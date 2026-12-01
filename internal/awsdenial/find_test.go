package awsdenial_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/statik/site-reliability-clanker/internal/awsdenial"
	"github.com/statik/site-reliability-clanker/internal/awsdenial/denialtest"
)

func TestFindTakesTheIDAndTheRegionFromTheLinkOnce(t *testing.T) {
	got := awsdenial.Find(denialtest.TagRoleError)
	want := []awsdenial.Ref{{ID: denialtest.TagRoleID, Region: "us-east-1"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Find = %+v, want %+v", got, want)
	}
}

func TestFindKeepsTwoRefusalsInTheOrderOfTheText(t *testing.T) {
	second := strings.ReplaceAll(strings.ReplaceAll(denialtest.TagRoleError, "us-east-1",
		"eu-west-1"), denialtest.TagRoleID, denialtest.ChecksID)
	got := awsdenial.Find(second + "\n\n" + denialtest.TagRoleError)
	want := []awsdenial.Ref{{ID: denialtest.ChecksID, Region: "eu-west-1"},
		{ID: denialtest.TagRoleID, Region: "us-east-1"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Find = %+v, want %+v", got, want)
	}
}

func TestFindReadsAnIDThatOpenTofuWrapped(t *testing.T) {
	text := "│ call the GetRequestAuthorizationDetails API with the following authorization\n" +
		"│ id:\n│ " + denialtest.ChecksID + "\n╵"
	got := awsdenial.Find(text)
	want := []awsdenial.Ref{{ID: denialtest.ChecksID}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Find = %+v, want %+v", got, want)
	}
}

func TestFindReadsAnEncodedMessage(t *testing.T) {
	got := awsdenial.Find("│ " + denialtest.EncodedError + "\n")
	want := []awsdenial.Ref{{Encoded: denialtest.Encoded}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Find = %+v, want %+v", got, want)
	}
}

func TestFindIgnoresWhatIsNotAnIDOrARegion(t *testing.T) {
	for name, text := range map[string]string{
		"no reference": "Error: creating IAM Role: AccessDenied: not authorized",
		"short ID":     "authorization id: abc123",
		"capital ID":   "authorization id: ABCDEFGHIJKLMNOPQRSTUVWXY",
		"empty":        "",
		"bad region": "https://x.example?region=evil.example" +
			"#/authorization-details/abcdefghijklmnopq",
		"region pattern": "?region=../../x#/authorization-details/abcdefghijklmnopq",
	} {
		if got := awsdenial.Find(text); len(got) != 0 {
			t.Errorf("%s: Find = %+v, want nothing", name, got)
		}
	}
}

func TestFindReturnsAtMostMaxRefs(t *testing.T) {
	var text strings.Builder
	for i := range awsdenial.MaxRefs + 3 {
		text.WriteString("authorization id: abcdefghijklmnop" + string(rune('a'+i)) + "\n")
	}
	if got := awsdenial.Find(text.String()); len(got) != awsdenial.MaxRefs {
		t.Fatalf("Find returned %d references, want %d", len(got), awsdenial.MaxRefs)
	}
}
