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
	name   string // web console message key
	prompt string
	answer string
}

const answerFormat = "\n\nWork it out step by step, then finish with one last line in exactly this form:\nANSWER: <value>"

var (
	answerPattern = regexp.MustCompile(`(?i)answer\s*[:：]\s*\**\s*(.+)`)
	probeWords    = strings.Fields("river amber window garden silver castle forest marble candle bridge harbor meadow lantern copper valley thunder pepper velvet orchard compass saddle ribbon pocket winter summer planet mirror engine basket feather")
)

func newQuestions() []question {
	puzzle, box := boxPuzzle()
	a, b, c, d := 120+rand.IntN(800), 23+rand.IntN(70), 110+rand.IntN(300), 12+rand.IntN(60)
	arithmetic := question{
		name:   "Multi-step arithmetic",
		prompt: fmt.Sprintf("Compute %d × %d − %d × %d.", a, b, c, d),
		answer: strconv.Itoa(a*b - c*d),
	}

	base, exponent, modulus := 3+rand.IntN(9), 20+rand.IntN(60), []int{13, 17, 19, 23, 29}[rand.IntN(5)]
	power := 1
	for range exponent {
		power = power * base % modulus
	}
	modular := question{
		name:   "Modular exponentiation",
		prompt: fmt.Sprintf("What is the remainder when %d^%d is divided by %d?", base, exponent, modulus),
		answer: strconv.Itoa(power),
	}

	day := time.Date(2027+rand.IntN(8), time.Month(1+rand.IntN(12)), 1+rand.IntN(28), 0, 0, 0, 0, time.UTC)
	offset := 90 + rand.IntN(400)
	calendar := question{
		name:   "Calendar reasoning",
		prompt: fmt.Sprintf("Which day of the week is %d days after %s? Answer with the English name of the day.", offset, day.Format("January 2, 2006")),
		answer: day.AddDate(0, 0, offset).Weekday().String(),
	}

	letters := make([]byte, 26)
	for i := range letters {
		letters[i] = "rrsteanw"[rand.IntN(8)]
	}
	counting := question{
		name:   "Letter counting",
		prompt: fmt.Sprintf("How many times does the letter \"r\" appear in \"%s\"?", letters),
		answer: strconv.Itoa(strings.Count(string(letters), "r")),
	}

	token := make([]byte, 12)
	for i := range token {
		token[i] = byte('a' + rand.IntN(26))
	}
	reversed := slices.Clone(token)
	slices.Reverse(reversed)
	reversal := question{
		name:   "String manipulation",
		prompt: fmt.Sprintf("Write the string \"%s\" backwards.", token),
		answer: string(reversed),
	}

	x, y, m, n := 2+rand.IntN(9), 3+rand.IntN(9), 37+rand.IntN(40), 6+rand.IntN(3)
	p, q := x, y
	for i := 1; i <= n; i++ {
		p, q = q, (p*i+q)%m
	}
	tracing := question{
		name: "Code tracing",
		prompt: fmt.Sprintf("What does this Python program print?\n\ndef f(n):\n    a, b = %d, %d\n    for i in range(1, n + 1):\n        a, b = b, (a * i + b) %% %d\n    return a * 100 + b\n\nprint(f(%d))",
			x, y, m, n),
		answer: strconv.Itoa(p*100 + q),
	}

	runners := []string{"Ada", "Bo", "Cy", "Dee", "Eli", "Fay", "Gus"}
	rand.Shuffle(len(runners), func(i, j int) { runners[i], runners[j] = runners[j], runners[i] })
	clues := make([]string, 0, len(runners)-1)
	for i := range len(runners) - 1 {
		clues = append(clues, fmt.Sprintf("%s finished after %s.", runners[i+1], runners[i]))
	}
	rand.Shuffle(len(clues), func(i, j int) { clues[i], clues[j] = clues[j], clues[i] })
	place := rand.IntN(3) + 2
	ordering := question{
		name:   "Ordering constraints",
		prompt: fmt.Sprintf("Seven runners finished a race with no ties. %s Who finished in position %d?", strings.Join(clues, " "), place+1),
		answer: runners[place],
	}

	decimal := 4000 + rand.IntN(40000)
	conversion := question{
		name:   "Base conversion",
		prompt: fmt.Sprintf("Write the decimal number %d in base 7, digits only.", decimal),
		answer: strconv.FormatInt(int64(decimal), 7),
	}

	low, high := 100+rand.IntN(200), 600+rand.IntN(400)
	divisor, excluded := []int{6, 7, 9}[rand.IntN(3)], []int{4, 5, 11}[rand.IntN(3)]
	total := 0
	for i := low; i <= high; i++ {
		if i%divisor == 0 && i%excluded != 0 {
			total++
		}
	}
	conditions := question{
		name:   "Counting with conditions",
		prompt: fmt.Sprintf("How many integers from %d to %d inclusive are divisible by %d but not by %d?", low, high, divisor, excluded),
		answer: strconv.Itoa(total),
	}

	// The first five make up the quick scan.
	questions := []question{arithmetic, {name: "Logic puzzle", prompt: puzzle, answer: box}, tracing, calendar, reversal, modular, counting, ordering, conversion, conditions}
	for i := range questions {
		questions[i].prompt += answerFormat
	}
	return questions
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
	text = strings.ToLower(strings.NewReplacer("*", "", "`", "", "\"", "", "$", "", ",", "", "box ", "", "Box ", "", "−", "-").Replace(text))
	return strings.Trim(text, " .<>\t\r\n")
}

// words is filler text of roughly one token per word, different in every call.
func words(count int) string {
	var text strings.Builder
	for range count {
		text.WriteString(probeWords[rand.IntN(len(probeWords))])
		text.WriteByte(' ')
	}
	return text.String()
}

func nonce() string {
	return fmt.Sprintf("%08X", rand.Uint32())
}
