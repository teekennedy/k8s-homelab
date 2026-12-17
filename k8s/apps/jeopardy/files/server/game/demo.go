package game

// DemoRounds is the board a new game starts with, to try everything out
// before the real board is written in the editor.
func DemoRounds() []Round {
	cat := func(name string, clues ...[2]string) Category {
		c := Category{ID: NewID(), Name: name}
		for i, q := range clues {
			c.Clues = append(c.Clues, Clue{ID: NewID(), Value: (i + 1) * 100, Text: q[0], Answer: q[1]})
		}
		return c
	}
	slop := Category{ID: NewID(), Name: "Slop or Not?"}
	for i := range 5 {
		q := Clue{ID: NewID(), Value: (i + 1) * 100, Text: "Slop or not?", Answer: "See each example"}
		for j := range 6 {
			ans := "Not slop"
			if (i+j)%2 == 0 {
				ans = "Slop (AI)"
			}
			q.Examples = append(q.Examples, Example{Text: "Example " + string(rune('1'+j)) + ": upload a picture in the editor", Answer: ans})
		}
		slop.Clues = append(slop.Clues, q)
	}
	movies := cat("Movies",
		[2]string{"In \"Finding Nemo\", Nemo is this kind of fish", "What is a clownfish?"},
		[2]string{"\"Here's looking at you, kid\" is a line from this 1942 film", "What is Casablanca?"},
		[2]string{"In 1998 this James Cameron epic became the first film to gross $1 billion worldwide", "What is Titanic?"},
		[2]string{"He directed both \"Jaws\" and \"E.T. the Extra-Terrestrial\"", "Who is Steven Spielberg?"},
		[2]string{"\"Snow White and the Seven Dwarfs\" was the first full-length feature from this studio", "What is Disney?"},
	)
	movies.Clues[3].DailyDouble = true
	return []Round{
		{
			ID: NewID(), Name: "Jeopardy!", Kind: KindBoard,
			Categories: []Category{
				slop,
				cat("Science",
					[2]string{"This gas makes up about 78% of Earth's atmosphere", "What is nitrogen?"},
					[2]string{"Its chemical formula is H2O", "What is water?"},
					[2]string{"This organelle is known as the powerhouse of the cell", "What is the mitochondrion?"},
					[2]string{"This ringed planet has the most known moons", "What is Saturn?"},
					[2]string{"This element, atomic number 79, has the symbol Au", "What is gold?"},
				),
				cat("World Capitals",
					[2]string{"Canberra is the capital of this country", "What is Australia?"},
					[2]string{"This city on the Ottawa River is Canada's capital", "What is Ottawa?"},
					[2]string{"Brasília replaced this city as Brazil's capital in 1960", "What is Rio de Janeiro?"},
					[2]string{"This capital on the Danube was formed by uniting three cities in 1873", "What is Budapest?"},
					[2]string{"At about 3,640 meters, this Bolivian seat of government is the world's highest", "What is La Paz?"},
				),
				movies,
				cat("Food & Drink",
					[2]string{"Guacamole is made mostly from this fruit", "What is the avocado?"},
					[2]string{"This flat pasta's name means \"little tongues\" in Italian", "What is linguine?"},
					[2]string{"Harvested from crocus flowers, it's the world's most expensive spice by weight", "What is saffron?"},
					[2]string{"True Champagne must come from this country", "What is France?"},
					[2]string{"This Japanese condiment is traditionally grated from a rhizome on sharkskin", "What is wasabi?"},
				),
				cat("Animals",
					[2]string{"The largest animal known to have ever lived", "What is the blue whale?"},
					[2]string{"A group of these big cats is called a pride", "What are lions?"},
					[2]string{"This flightless bird is a national symbol of New Zealand", "What is the kiwi?"},
					[2]string{"This egg-laying mammal has a bill like a duck's", "What is the platypus?"},
					[2]string{"An octopus has this many hearts", "What is three?"},
				),
			},
		},
		{
			ID: NewID(), Name: "Final Jeopardy!", Kind: KindFinal,
			Final: &FinalClue{
				Category: "Inventions",
				Text:     "In 1876 he received a patent for \"improvements in telegraphy\", better known as the telephone",
				Answer:   "Who is Alexander Graham Bell?",
			},
		},
	}
}
