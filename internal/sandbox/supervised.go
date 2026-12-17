package sandbox

// BoxMarkVar is the variable every process of a direct box is started with,
// its value the box's id. A process that outlived what started it (a setup
// step's background server, a job's once its supervisor was killed) is known by
// it to be the box's, at the box's keep and its release.
//
// NOT HOME, which names the box too: commands give their children another one.
const BoxMarkVar = "CREWLET_BOX_ID"
