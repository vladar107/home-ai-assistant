package parcel

func SetSpawn(l *Loop, spawn func(func())) { l.spawn = spawn }
