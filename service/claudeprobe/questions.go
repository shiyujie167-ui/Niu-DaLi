package claudeprobe

import (
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// question is one reasoning task whose answer is computed here, so grading
// needs no judge model. Every run draws new numbers: an upstream cannot have
// the answers cached.
type question struct {
	dimension string // web console message keys
	name      string
	prompt    string
	answer    string
}

// questionsPerDimension questions test each of the six dimensions.
const questionsPerDimension = 2

const answerFormat = "\n\nWork it out step by step, then finish with one last line in exactly this form:\nANSWER: <value>"

var (
	answerPattern = regexp.MustCompile(`(?i)answer\s*[:：]\s*\**\s*(.+)`)
	probeWords    = strings.Fields("river amber window garden silver castle forest marble candle bridge harbor meadow lantern copper valley thunder pepper velvet orchard compass saddle ribbon pocket winter summer planet mirror engine basket feather")
)

func newQuestions() []question {
	questions := slices.Concat(mathQuestions(), logicQuestions(), codeQuestions(), languageQuestions(), spaceQuestions(), lookupQuestions())
	for i := range questions {
		questions[i].prompt += answerFormat
	}
	return questions
}

func mathQuestions() []question {
	base, exponent, modulus := 3+rand.IntN(40), 60+rand.IntN(120), []int{89, 97, 101, 103, 107, 109, 113}[rand.IntN(7)]
	power := 1
	for range exponent {
		power = power * base % modulus
	}

	low, high := 100+rand.IntN(400), 2600+rand.IntN(900)
	first, second, excluded := []int{6, 8, 9}[rand.IntN(3)], []int{7, 11, 13}[rand.IntN(3)], []int{5, 10}[rand.IntN(2)]
	total := 0
	for i := low; i <= high; i++ {
		if (i%first == 0 || i%second == 0) && i%excluded != 0 {
			total++
		}
	}
	return []question{
		{"Math", "Modular exponentiation", fmt.Sprintf("What is the remainder when %d^%d is divided by %d?", base, exponent, modulus), strconv.Itoa(power)},
		{"Math", "Counting with conditions", fmt.Sprintf("How many integers from %d to %d inclusive are divisible by %d or by %d, but not by %d?", low, high, first, second, excluded), strconv.Itoa(total)},
	}
}

func logicQuestions() []question {
	runners := []string{"Ada", "Bo", "Cy", "Dee", "Eli", "Fay", "Gus", "Hal"}
	rand.Shuffle(len(runners), func(i, j int) { runners[i], runners[j] = runners[j], runners[i] })
	clues := make([]string, 0, len(runners)-1)
	for i := range len(runners) - 1 {
		clues = append(clues, fmt.Sprintf("%s finished after %s.", runners[i+1], runners[i]))
	}
	rand.Shuffle(len(clues), func(i, j int) { clues[i], clues[j] = clues[j], clues[i] })
	place := rand.IntN(4) + 2

	puzzle, liars := liarPuzzle()
	return []question{
		{"Logic", "Truth-tellers and liars", puzzle, liars},
		{"Logic", "Ordering constraints", fmt.Sprintf("Eight runners finished a race with no ties. %s Who finished in position %d counted from the last?", strings.Join(clues, " "), len(runners)-place), runners[place]},
	}
}

// liarPuzzle has six islanders accuse each other so that exactly one group of
// liars explains everything said. The answer is their initials in order.
func liarPuzzle() (prompt string, answer string) {
	const islanders = 6
	for {
		var lines strings.Builder
		var claims [islanders]func(liars int) bool
		for speaker := range claims {
			a, b := rand.IntN(islanders), rand.IntN(islanders)
			if a == speaker || b == speaker || a == b {
				a, b = (speaker+1+rand.IntN(2))%islanders, (speaker+3+rand.IntN(2))%islanders
			}
			lies := func(liars, who int) bool { return liars>>who&1 == 1 }
			switch rand.IntN(3) {
			case 0:
				claims[speaker] = func(liars int) bool { return lies(liars, a) }
				fmt.Fprintf(&lines, "%c says: %c is a liar.\n", 'A'+speaker, 'A'+a)
			case 1:
				claims[speaker] = func(liars int) bool { return lies(liars, a) == lies(liars, b) }
				fmt.Fprintf(&lines, "%c says: %c and %c are of the same kind.\n", 'A'+speaker, 'A'+a, 'A'+b)
			default:
				claims[speaker] = func(liars int) bool { return lies(liars, a) != lies(liars, b) }
				fmt.Fprintf(&lines, "%c says: exactly one of %c and %c is a liar.\n", 'A'+speaker, 'A'+a, 'A'+b)
			}
		}
		var solutions []int
		for liars := range 1 << islanders {
			consistent := true
			for speaker, claim := range claims {
				consistent = consistent && claim(liars) != (liars>>speaker&1 == 1)
			}
			if consistent {
				solutions = append(solutions, liars)
			}
		}
		if len(solutions) != 1 || solutions[0] == 0 {
			continue
		}
		for who := range islanders {
			if solutions[0]>>who&1 == 1 {
				answer += string(rune('A' + who))
			}
		}
		return "Each of six islanders is either a truth-teller, whose statements are all true, or a liar, whose statements are all false.\n" +
			lines.String() + "Who are the liars? Give their letters in alphabetical order without spaces.", answer
	}
}

func codeQuestions() []question {
	x, y, m, n := 2+rand.IntN(9), 3+rand.IntN(9), 37+rand.IntN(40), 11+rand.IntN(4)
	p, q := x, y
	for i := 1; i <= n; i++ {
		p, q = q, (p*i+q)%m
	}

	queue := make([]int, 5)
	for i := range queue {
		queue[i] = 2 + rand.IntN(14)
	}
	start := strings.ReplaceAll(fmt.Sprint(queue), " ", ", ")
	rounds, sum := 10+rand.IntN(3), 0
	for i := 1; i <= rounds; i++ {
		head := queue[0]
		queue = queue[1:]
		if (head+i)%3 == 0 {
			queue = append(queue, head*2%17)
		} else {
			queue = slices.Insert(queue, 1, head+1)
		}
		sum += head * i
	}
	return []question{
		{"Code", "Code tracing", fmt.Sprintf("What does this Python program print?\n\ndef f(n):\n    a, b = %d, %d\n    for i in range(1, n + 1):\n        a, b = b, (a * i + b) %% %d\n    return a * 100 + b\n\nprint(f(%d))", x, y, m, n), strconv.Itoa(p*100 + q)},
		{"Code", "Queue simulation", fmt.Sprintf("What does this Python program print?\n\nq = %s\ns = 0\nfor i in range(1, %d):\n    x = q.pop(0)\n    if (x + i) %% 3 == 0:\n        q.append(x * 2 %% 17)\n    else:\n        q.insert(1, x + 1)\n    s += x * i\nprint(s)", start, rounds+1), strconv.Itoa(sum)},
	}
}

func languageQuestions() []question {
	token := make([]byte, 18)
	for i := range token {
		token[i] = byte('a' + rand.IntN(26))
	}
	kept := slices.DeleteFunc(slices.Clone(token), func(char byte) bool { return strings.ContainsRune("aeiou", rune(char)) })
	slices.Reverse(kept)

	list := slices.Clone(probeWords)
	rand.Shuffle(len(list), func(i, j int) { list[i], list[j] = list[j], list[i] })
	list = list[:9]
	sorted := slices.Clone(list)
	slices.SortFunc(sorted, func(a, b string) int {
		if order := int(a[len(a)-1]) - int(b[len(b)-1]); order != 0 {
			return order
		}
		return strings.Compare(a, b)
	})
	var initials strings.Builder
	for _, word := range sorted {
		initials.WriteByte(word[0])
	}
	return []question{
		{"Language", "String manipulation", fmt.Sprintf("Take the string \"%s\", delete every vowel (a, e, i, o, u), and write what is left backwards.", token), string(kept)},
		{"Language", "Sorting by rule", fmt.Sprintf("Sort these words by their last letter, and words with the same last letter alphabetically: %s. Then write the first letters of the sorted words as one string.", strings.Join(list, ", ")), initials.String()},
	}
}

func spaceQuestions() []question {
	var moves []string
	x, y, heading := 0, 0, 0 // 0 is north, then clockwise
	for range 14 {
		steps := 1 + rand.IntN(6)
		turn := []string{"left", "right", "around"}[rand.IntN(3)]
		heading = (heading + map[string]int{"left": 3, "right": 1, "around": 2}[turn]) % 4
		x += []int{0, 1, 0, -1}[heading] * steps
		y += []int{1, 0, -1, 0}[heading] * steps
		moves = append(moves, fmt.Sprintf("turn %s and walk %d", turn, steps))
	}

	day := time.Date(2027+rand.IntN(8), time.Month(1+rand.IntN(12)), 1+rand.IntN(28), 0, 0, 0, 0, time.UTC)
	offset := 400 + rand.IntN(900)
	return []question{
		{"Space and time", "Grid navigation", "A robot stands at x = 0, y = 0 and faces north, where y grows; x grows to the east. It follows these steps in order: " + strings.Join(moves, "; ") + ". Where does it end? Write the position as x;y", fmt.Sprintf("%d;%d", x, y)},
		{"Space and time", "Calendar reasoning", fmt.Sprintf("Which day of the week is %d days after %s? Answer with the English name of the day.", offset, day.Format("January 2, 2006")), day.AddDate(0, 0, offset).Weekday().String()},
	}
}

func lookupQuestions() []question {
	const staff = 40
	cityNames := []string{"Lisbon", "Nairobi", "Osaka", "Quito", "Tallinn"}
	order := rand.Perm(staff)
	managers, codes, homes := make([]int, staff), make([]int, staff), make([]string, staff)
	var table strings.Builder
	table.WriteString("employee | manager | city | badge\n")
	for i := range staff {
		managers[i], codes[i], homes[i] = (i+1+rand.IntN(staff-1))%staff, 1000+rand.IntN(9000), cityNames[rand.IntN(len(cityNames))]
	}
	for _, i := range order {
		fmt.Fprintf(&table, "E%02d | E%02d | %s | %d\n", i, managers[i], homes[i], codes[i])
	}
	who, city, limit := rand.IntN(staff), cityNames[rand.IntN(len(cityNames))], 4000+rand.IntN(3000)
	matches := 0
	for i := range staff {
		if homes[i] == city && codes[i] > limit {
			matches++
		}
	}
	return []question{
		{"Lookup", "Multi-hop lookup", fmt.Sprintf("%s\nWhat is the badge of the manager of the manager of the manager of E%02d?", table.String(), who), strconv.Itoa(codes[managers[managers[managers[who]]]])},
		{"Lookup", "Filtered counting", fmt.Sprintf("%s\nHow many employees live in %s and have a badge above %d?", table.String(), city, limit), strconv.Itoa(matches)},
	}
}

// boxPuzzle states four labels of which exactly one is true, with exactly one
// box that satisfies that.
func boxPuzzle() (prompt string, answer string) {
	for {
		var lines strings.Builder
		var claims [4]func(prize int) bool
		for box := range claims {
			about, denied := rand.IntN(4), rand.IntN(2) == 0
			claims[box] = func(prize int) bool { return (prize == about) != denied }
			verb := "is"
			if denied {
				verb = "is not"
			}
			fmt.Fprintf(&lines, "Box %c says: the prize %s in box %c.\n", 'A'+box, verb, 'A'+about)
		}
		solutions := make([]int, 0, 4)
		for prize := range claims {
			truths := 0
			for _, claim := range claims {
				if claim(prize) {
					truths++
				}
			}
			if truths == 1 {
				solutions = append(solutions, prize)
			}
		}
		if len(solutions) == 1 {
			return "One of four boxes holds a prize, and exactly one of these labels is true.\n" + lines.String() + "Which box holds the prize?", string(rune('A' + solutions[0]))
		}
	}
}

// grade compares the last stated answer with the expected one, ignoring
// markup, digit grouping and case.
func (q question) grade(text string) (stated string, correct bool) {
	matches := answerPattern.FindAllStringSubmatch(text, -1)
	if len(matches) == 0 {
		return "", false
	}
	stated = normalizeAnswer(matches[len(matches)-1][1])
	return stated, stated == normalizeAnswer(q.answer)
}

func normalizeAnswer(text string) string {
	text = strings.ToLower(strings.NewReplacer("*", "", "`", "", "\"", "", "$", "", ",", "", "box ", "", "Box ", "", "(", "", ")", "", " ", "", "−", "-").Replace(text))
	return strings.Trim(text, " .<>\t\r\n")
}

// words is filler text of at least this many words, different in every call.
// It is plain prose, because safety filters suspect a code in random words.
func words(count int) string {
	sellers, buyers := strings.Fields("baker grocer florist farmer tailor potter"), strings.Fields("teacher nurse painter driver cook student")
	goods, cities := strings.Fields("apples candles roses baskets blankets cups"), strings.Fields("Lisbon Nairobi Osaka Quito Tallinn")
	days := strings.Fields("Monday Tuesday Wednesday Thursday Friday Saturday")
	pick := func(list []string) string { return list[rand.IntN(len(list))] }
	var text strings.Builder
	for written := 0; written < count; written += 13 {
		fmt.Fprintf(&text, "On %s the %s from %s sold %d %s to a young %s. ", pick(days), pick(sellers), pick(cities), 2+rand.IntN(88), pick(goods), pick(buyers))
	}
	return text.String()
}

func nonce() string {
	return fmt.Sprintf("%08X", rand.Uint32())
}
