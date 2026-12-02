package attendance

// DefaultDayShiftRule 默认车间生产白班
var DefaultDayShiftRule = ShiftRule{
	ShiftCode:           ShiftDay,
	ShiftName:           "车间生产白班 (08:00-20:00)",
	StartTime:           "08:00:00",
	EndTime:             "20:00:00",
	IsCrossDay:          false,
	ClockInWindowStart:  "06:30:00",
	ClockInWindowEnd:    "10:00:00",
	ClockOutWindowStart: "19:30:00",
	ClockOutWindowEnd:   "22:30:00",
	LateTolerance:       0,
	EarlyTolerance:      0,
	StandardWorkHours:   11.0,
	MealBreaks: []MealBreak{
		{StartTime: "12:00:00", EndTime: "12:30:00", IsNextDay: false},
		{StartTime: "18:00:00", EndTime: "18:30:00", IsNextDay: false},
	},
}

// DefaultNightShiftRule 默认车间生产晚班
var DefaultNightShiftRule = ShiftRule{
	ShiftCode:           ShiftNight,
	ShiftName:           "车间生产晚班 (20:00-次日08:00)",
	StartTime:           "20:00:00",
	EndTime:             "08:00:00",
	IsCrossDay:          true,
	ClockInWindowStart:  "18:30:00",
	ClockInWindowEnd:    "22:00:00",
	ClockOutWindowStart: "07:30:00",
	ClockOutWindowEnd:   "10:30:00",
	LateTolerance:       0,
	EarlyTolerance:      0,
	StandardWorkHours:   11.5,
	MealBreaks: []MealBreak{
		{StartTime: "00:00:00", EndTime: "00:30:00", IsNextDay: true},
	},
}
