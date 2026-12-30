// The game people play in the browser, as the command line can play it too.
package main

import "context"

const partyDir = "party" // in gamesDir

// partyPlayers are the eight models of the voice game, from eight companies.
func partyPlayers() (map[string]Player, error) {
	players, err := routedPlayers(aiTargets)
	if err != nil {
		return nil, err
	}
	for label, effort := range aiEfforts {
		players[label].(*routedModel).effort = effort
	}
	return players, nil
}

// inAHurry has another model help out whichever is slow, for when people wait.
func inAHurry(players map[string]Player) map[string]Player {
	hurry := map[string]Player{}
	for label, p := range players {
		spare := players["GPT"]
		if label == "GPT" {
			spare = players["Gemini"]
		}
		hurry[label] = hurried{p, spare, tooSlow}
	}
	return hurry
}

// partyRules has the game go on after a vote, with helpers that check and judge
// the clues. The argument is an open floor once Speak is set as well.
func (g *Game) partyRules(players map[string]Player) {
	g.Elimination = true
	g.Stranger = players["GPT"]
	g.Experts = []Player{players["GPT"], players["Claude"]}
	g.Persona = map[string]string{}
	for seat, p := range personas {
		g.Persona[seat] = p.prompt
	}
}

// inSilence is for a party without people: a line is over once it is written.
func inSilence(context.Context, string, string) {}
